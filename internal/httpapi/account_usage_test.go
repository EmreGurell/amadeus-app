package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/providerusage"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

func TestAccountsUsageIncludesProviderQuotaAndSupportsRefresh(t *testing.T) {
	pool := accounts.New()
	a := accounts.Account{ID: "fixture-cloud", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", ConfigPath: t.TempDir(), Command: "claude", Active: true}
	if pool.Add(a) != nil {
		t.Fatal("fixture account failed")
	}
	local := accounts.Account{ID: "fixture-local", Brand: "ollama", Local: true, Command: "ollama", Active: true}
	if pool.Add(local) != nil {
		t.Fatal("fixture account failed")
	}
	var seconds atomic.Int64
	seconds.Store(1792458000)
	var calls atomic.Int32
	usage := providerusage.New(providerusage.Dependencies{Now: func() time.Time { return time.Unix(seconds.Load(), 0) }, Probe: func(context.Context, accounts.Account) providerusage.Quota {
		calls.Add(1)
		return providerusage.Quota{ProviderQuotaKnown: true, QuotaState: "ok", Windows: []providerusage.Window{{Kind: "five_hour", PercentUsed: 42}}}
	}})

	r := router.New(pool, &fakeExecutor{}, receipt.NewWriter(t.TempDir()))
	h := NewHandler(r, testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), pool, testAccountAuthDeps(t), nil, WithProviderUsage(usage))
	read := func(url string) accountsUsageResponse {
		rec := doRequest(t, h, http.MethodGet, url, "", nil)
		if rec.Code != 200 {
			t.Fatal("usage endpoint failed")
		}
		var got accountsUsageResponse
		if json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatal("invalid response")
		}
		return got
	}
	deadline := time.Now().Add(time.Second)
	for {
		got := read("/v1/accounts/usage")
		if len(got.Accounts) != 2 {
			t.Fatal("account roster changed")
		}
		if got.Accounts[1].QuotaState != "unsupported" || got.Accounts[1].Stale {
			t.Fatal("local account has quota")
		}
		q := got.Accounts[0]
		if q.ProviderQuotaKnown {
			if q.QuotaState != "ok" || q.Stale || len(q.Windows) != 1 || q.Windows[0].PercentUsed != 42 || q.QuotaUpdatedAt == nil {
				t.Fatal("provider fields lost")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background usage fetch timed out")
		}
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatal("endpoint bypassed cache")
	}
	seconds.Add(60)
	read("/v1/accounts/usage?refresh=true")
	deadline = time.Now().Add(time.Second)
	for calls.Load() != 2 {
		if time.Now().After(deadline) {
			t.Fatal("refresh was not forwarded")
		}
		time.Sleep(time.Millisecond)
	}
}
