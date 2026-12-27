package providerusage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"strings"
	"sync"

	"amadeus/internal/accounts"
	"amadeus/internal/cliexec"
)

// app-server touches the state DB. Share the lock across service instances and
// account aliases, keyed by the resolved CODEX_HOME rather than roster ID.
var codexHomes sync.Map

func lockHome(ctx context.Context, home string) (func(), bool) {
	value, _ := codexHomes.LoadOrStore(home, make(chan struct{}, 1))
	slot := value.(chan struct{})
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	case <-ctx.Done():
		return nil, false
	}
}
func newCLIProbe(base string) func(context.Context, accounts.Account) Quota {
	if base == "" {
		base = accounts.DefaultConfigBaseDir
	}
	executor := cliexec.New(base)
	return func(ctx context.Context, a accounts.Account) (q Quota) {
		q = emptyQuota("unavailable")
		env, err := executor.AccountEnv(a)
		if err != nil {
			return q
		}
		args := []string{"app-server"}
		if a.Brand == "claude" {
			args = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--setting-sources", "", "--tools", ""}
		}
		cmd := exec.CommandContext(ctx, a.Command, args...)
		cmd.Env = env
		stderr := &boundedDiagnostic{}
		cmd.Stderr = stderr
		cliexec.IsolateProcessGroup(cmd)
		input, err := cmd.StdinPipe()
		if err != nil {
			return q
		}
		defer input.Close()
		output, err := cmd.StdoutPipe()
		if err != nil {
			return q
		}
		if cmd.Start() != nil {
			return q
		}
		// app-server and stream-json intentionally stay alive after the response.
		// Always reap the whole group, including on successful reads.
		defer func() {
			_ = cmd.Cancel()
			_ = cmd.Wait()
			if q.QuotaState == "unavailable" {
				q = authError(json.RawMessage(stderr.Bytes()))
			}
		}()
		enc := json.NewEncoder(input)
		scan := bufio.NewScanner(io.LimitReader(output, 4<<20))
		scan.Buffer(make([]byte, 4096), 1<<20)
		if a.Brand == "claude" {
			return claudeProbe(enc, scan)
		}
		return codexProbe(enc, scan)
	}
}
func authError(raw json.RawMessage) Quota {
	q := emptyQuota("unavailable")
	text := strings.ToLower(string(raw))
	for _, signal := range []string{"not logged in", "not authenticated", "authentication_failed", "authentication required", "unauthorized", "login required", "please log in", "token expired", "auth_expired"} {
		if strings.Contains(text, signal) {
			q.QuotaState = "auth_expired"
			q.QuotaMessage = "CLI ile yeniden giriş gerekebilir"
			break
		}
	}
	return q
}
func claudeProbe(enc *json.Encoder, scan *bufio.Scanner) Quota {
	send := func(id, subtype string) bool {
		return enc.Encode(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": subtype, "skip_behaviors": true}}) == nil
	}
	read := func(id string) (json.RawMessage, Quota, bool) {
		for scan.Scan() {
			var reply struct {
				Type     string `json:"type"`
				Response struct {
					Subtype  string          `json:"subtype"`
					ID       string          `json:"request_id"`
					Response json.RawMessage `json:"response"`
					Error    json.RawMessage `json:"error"`
				} `json:"response"`
			}
			if json.Unmarshal(scan.Bytes(), &reply) != nil || reply.Type != "control_response" || reply.Response.ID != id {
				continue
			}
			if reply.Response.Subtype != "success" {
				return nil, authError(reply.Response.Error), false
			}
			return reply.Response.Response, Quota{}, true
		}
		return nil, emptyQuota("unavailable"), false
	}
	if !send("usage-init", "initialize") {
		return emptyQuota("unavailable")
	}
	if _, q, ok := read("usage-init"); !ok {
		return q
	}
	if !send("usage-read", "get_usage") {
		return emptyQuota("unavailable")
	}
	data, q, ok := read("usage-read")
	if !ok {
		return q
	}
	var usage struct {
		Available *bool           `json:"rate_limits_available"`
		Limits    json.RawMessage `json:"rate_limits"`
	}
	if json.Unmarshal(data, &usage) != nil {
		return emptyQuota("unavailable")
	}
	if usage.Available != nil && !*usage.Available {
		return emptyQuota("unsupported")
	}
	windows := claudeWindows(usage.Limits, false)
	if len(windows) == 0 {
		return emptyQuota("unavailable")
	}
	return Quota{Windows: windows, ProviderQuotaKnown: true, QuotaState: "ok"}
}
func codexProbe(enc *json.Encoder, scan *bufio.Scanner) Quota {
	send := func(id int, method string, params any) bool {
		return enc.Encode(map[string]any{"id": id, "method": method, "params": params}) == nil
	}
	read := func(id int) (json.RawMessage, Quota, bool) {
		for scan.Scan() {
			var reply struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(scan.Bytes(), &reply) != nil || reply.ID == nil || *reply.ID != id {
				continue
			}
			if len(reply.Error) > 0 && string(reply.Error) != "null" {
				return nil, authError(reply.Error), false
			}
			return reply.Result, Quota{}, true
		}
		return nil, emptyQuota("unavailable"), false
	}
	if !send(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "amadeus", "version": "1.0"}}) {
		return emptyQuota("unavailable")
	}
	if _, q, ok := read(1); !ok {
		return q
	}
	if enc.Encode(map[string]string{"method": "initialized"}) != nil || !send(2, "account/rateLimits/read", nil) {
		return emptyQuota("unavailable")
	}
	data, q, ok := read(2)
	if !ok {
		return q
	}
	var usage struct {
		Limits json.RawMessage `json:"rateLimits"`
	}
	if json.Unmarshal(data, &usage) != nil {
		return emptyQuota("unavailable")
	}
	windows := codexWindows(usage.Limits)
	if len(windows) == 0 {
		return emptyQuota("unavailable")
	}
	return Quota{Windows: windows, ProviderQuotaKnown: true, QuotaState: "ok"}
}

// Keep CLI diagnostics private and bounded; only the classified state escapes.
type boundedDiagnostic struct{ bytes.Buffer }

func (b *boundedDiagnostic) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 8192 - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.Buffer.Write(p)
	}
	return n, nil
}
