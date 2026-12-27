package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// runMCPServe is the stdio side of the bridge engine.
//
// It is deliberately thin: every JSON-RPC message a CLI writes on stdin is
// POSTed to the gateway's /v1/mcp and the reply is written back. The tool
// registry, the approval gate and the audit log all stay on the gateway, which
// is what makes a bridge session ask its permission question in the dashboard
// and land in the same allowlist as a native one. A second tool
// implementation living out here would be a second thing to keep in sync and a
// second place permissions could diverge.
//
// The primary bridge transport is HTTP - `claude --mcp-config` pointing
// straight at the gateway, verified live in Adım 10. This command is the
// fallback for a client that will only speak stdio.
func runMCPServe(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("mcp-serve", flag.ContinueOnError)
	fs.SetOutput(errOut)

	gateway := fs.String("gateway", envOr("AMADEUS_GATEWAY_URL", "http://127.0.0.1:8080"),
		"gateway taban adresi (AMADEUS_GATEWAY_URL)")
	session := fs.String("session", "", "oturum kimliği - onaylar ve oturum izinleri buna bağlanır (varsayılan: üretilir)")
	workDir := fs.String("workdir", "", "araçların içinde kalacağı kök dizin (varsayılan: bulunulan dizin)")
	// No default from the environment: -help prints a flag's default. The
	// environment value is read after parsing.
	token := fs.String("token", "", "gateway bearer token'ı. Değer süreç listesinde görünür; bunun yerine AMADEUS_TOKEN ortam değişkenini kullan (varsayılan o)")
	timeout := fs.Duration("timeout", 0, "tek bir araç çağrısının üst sınırı (0 = sınırsız; onay süresiz bekler)")

	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if *token != "" {
		// Kept for compatibility, but an argv value is visible to every local
		// process. The warning never carries the value.
		fmt.Fprintln(errOut, "amadeus mcp-serve: uyarı: -token değeri süreç listesinde görünür; AMADEUS_TOKEN ortam değişkenini kullan")
	} else {
		*token = os.Getenv("AMADEUS_TOKEN")
	}
	if *workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bulunulan dizin okunamadı: %w", err)
		}
		*workDir = wd
	}
	if *session == "" {
		*session = newSessionID()
	}

	endpoint, err := mcpEndpoint(*gateway, *session, *workDir)
	if err != nil {
		return err
	}
	if gatewayNeedsTLSWarning(*gateway) {
		fmt.Fprintf(errOut, "amadeus mcp-serve: uyarı: loopback dışındaki gateway HTTPS kullanmıyor; token ve MCP verileri ağda açık taşınabilir\n")
	}

	// No client timeout by default, and that is the same decision the approval
	// gate itself makes: a tools/call can sit for as long as it takes a person
	// to answer, and a transport that gave up after 30 seconds would turn
	// "waiting for you" into "the tool failed".
	client := &http.Client{Timeout: *timeout}

	return proxyStdio(ctx, client, endpoint, *token, in, out, errOut)
}

func gatewayNeedsTLSWarning(gateway string) bool {
	u, err := url.Parse(strings.TrimSpace(gateway))
	if err != nil || u.Host == "" || strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// proxyStdio forwards newline-delimited JSON-RPC between the client and the
// gateway.
func proxyStdio(ctx context.Context, client *http.Client, endpoint, token string, in io.Reader, out, errOut io.Writer) error {
	sc := bufio.NewScanner(in)
	// MCP messages carry tool results, which can be large. The default 64KB
	// token limit would silently truncate one into invalid JSON.
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	w := bufio.NewWriter(out)

	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}

		resp, err := postRPC(ctx, client, endpoint, token, []byte(line))
		if err != nil {
			// Reported on stderr rather than as a JSON-RPC error: the failure
			// is in the transport, not in the call, and inventing an error
			// response for a message that may have been a notification would
			// confuse the client's own bookkeeping.
			fmt.Fprintf(errOut, "amadeus mcp-serve: %v\n", err)
			continue
		}
		if len(resp) == 0 {
			// A notification. The gateway answers 202 with no body and the
			// client expects nothing back.
			continue
		}
		if _, err := w.Write(append(resp, '\n')); err != nil {
			return fmt.Errorf("yanıt yazılamadı: %w", err)
		}
		// Flushed per message: the client blocks on this line before sending
		// the next one, so buffering would deadlock the handshake.
		if err := w.Flush(); err != nil {
			return fmt.Errorf("flush: %w", err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("girdi okunamadı: %w", err)
	}
	return nil
}

func postRPC(ctx context.Context, client *http.Client, endpoint, token string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("istek hazırlanamadı: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gateway'e ulaşılamadı (%s): %w", endpoint, err)
	}
	defer res.Body.Close()

	data, err := io.ReadAll(io.LimitReader(res.Body, 8*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("yanıt okunamadı: %w", err)
	}
	if res.StatusCode == http.StatusAccepted {
		return nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gateway HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(data)))
	}
	return bytes.TrimSpace(data), nil
}

// mcpEndpoint builds the gateway URL for one bridge session.
//
// The session and workdir travel as query parameters because the gateway has
// to build a tool registry rooted somewhere, and the transport carries no
// other place to say where. Same trust level as POST /v1/harness/stream, which
// already takes its workdir from the caller.
func mcpEndpoint(gateway, session, workDir string) (string, error) {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(gateway), "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", fmt.Errorf("geçersiz gateway adresi %q", gateway)
	}
	u := *base
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/mcp"
	q := url.Values{}
	q.Set("session", session)
	q.Set("workdir", workDir)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
