package vaultsearch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/sourceembedding"
)

func TestLoopbackOnlyAcceptsOnlyLoopbackAddresses(t *testing.T) {
	for address, ok := range map[string]bool{
		"127.0.0.1:11434": true, "[::1]:11434": true, "127.9.9.9:80": true,
		"93.184.216.34:80": false, "10.0.0.5:11434": false, "[2001:db8::1]:80": false, "0.0.0.0:80": false, "not-an-address": false, "localhost:80": false,
	} {
		if err := loopbackOnly("tcp", address, nil); (err == nil) != ok {
			t.Errorf("%s: err = %v, want accepted=%v", address, err, ok)
		}
	}
}

func TestLocalClientDoesNotFollowARedirectOffTheEndpoint(t *testing.T) {
	var elsewhere atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	embedder := sourceembedding.NewOllamaClient(NewLocalClient())
	_, err := embedder.Embed(context.Background(), accounts.Account{BaseURL: redirector.URL}, "m", []string{"private note text"})
	if err == nil {
		t.Fatal("a redirected embedding call succeeded")
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("the redirect target received %d requests", elsewhere.Load())
	}
}

func TestLocalClientIgnoresTheProxyEnvironmentEvenForAnUppercaseLocalhost(t *testing.T) {
	var viaProxy atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { viaProxy.Add(1) }))
	defer proxy.Close()
	var direct atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"embeddings":[[1,0]]}`))
	}))
	defer server.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("NO_PROXY", "")
	port := server.URL[strings.LastIndex(server.URL, ":")+1:]
	for _, base := range []string{"http://LOCALHOST:" + port, "http://localhost:" + port} {
		if _, err := sourceembedding.NewOllamaClient(NewLocalClient()).Embed(context.Background(), accounts.Account{BaseURL: base}, "m", []string{"x"}); err != nil {
			t.Fatalf("%s: %v", base, err)
		}
	}
	if viaProxy.Load() != 0 || direct.Load() != 2 {
		t.Fatalf("through the proxy %d times, direct %d", viaProxy.Load(), direct.Load())
	}
}

func TestAFailedSaveIsRetriedAndShownAsAnError(t *testing.T) {
	f := newFixture(t, "")
	f.write("A.md", "# A\n\nvehicle")
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := f.service.dir
	f.service.dir = filepath.Join(blocker, "idx") // a directory cannot be made under a file
	if err := f.service.Refresh(context.Background()); err == nil {
		t.Fatal("the failed save was not reported")
	}
	if status := f.service.Status(); status.Reason != ReasonError {
		t.Fatalf("status = %+v", status)
	}
	f.service.dir = good
	calls := f.embedder.calls
	if err := f.service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.embedder.calls != calls {
		t.Fatal("the note was embedded again instead of just saved")
	}
	if _, err := os.Stat(filepath.Join(good, indexFile)); err != nil {
		t.Fatalf("the index was not saved on the retry: %v", err)
	}
	if status := f.service.Status(); status.Reason != ReasonReady {
		t.Fatalf("status = %+v", status)
	}
}
