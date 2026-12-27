package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/requestlog"
)

// requestLogFile is the request log's name inside a harness state directory,
// shared by `amadeus chat` (writer) and `amadeus requests` (reader) and equal
// to what the gateway opens under -harness-dir.
const requestLogFile = "requests.db"

// systemPreviewLines is how much of the system prompt `requests show` prints.
const systemPreviewLines = 5

// runRequests is the debugging view of the request log (H2.1a): which
// requests a session sent, and any one of them rebuilt exactly. It reads a
// local file only - no model, no network.
func runRequests(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, requestsUsage)
		return nil
	}
	switch args[0] {
	case "list":
		return runRequestsList(ctx, args[1:], out, errOut)
	case "show":
		return runRequestsShow(ctx, args[1:], out, errOut)
	default:
		return fmt.Errorf("bilinmeyen requests komutu %q - 'list' ya da 'show'", args[0])
	}
}

const requestsUsage = `amadeus requests - modele giden isteklerin günlüğü

  amadeus requests list -session <id> [-state-dir <dir>]
      Oturumun her isteği: sıra, zaman, adaptör, model, mesaj sayısı, token'lar,
      yeniden deneme, hata.

  amadeus requests show -session <id> -seq <n> [-json] [-state-dir <dir>]
      İsteği günlükten yeniden kurar. -json ProviderRequest'i JSON yazar;
      yoksa okunaklı özet.

Model çağırmaz, ağ kullanmaz; yalnız <state-dir>/requests.db okunur.
`

func requestsFlags(name string, errOut io.Writer) (*flag.FlagSet, *string, *string) {
	fs := flag.NewFlagSet("requests "+name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	stateDir := fs.String("state-dir", filepath.Join(amadeusHome(), "harness"), "harness durum dizini (gateway'de -harness-dir); requests.db burada")
	session := fs.String("session", "", "oturum kimliği (zorunlu)")
	return fs, stateDir, session
}

// openRequestLog opens an existing log. It refuses to create one: a mistyped
// -state-dir should say so, not leave an empty database behind.
func openRequestLog(stateDir string) (*requestlog.Store, error) {
	path := filepath.Join(stateDir, requestLogFile)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("istek günlüğü yok: %s (-state-dir doğru mu?)", path)
		}
		return nil, err
	}
	return requestlog.Open(path)
}

func runRequestsList(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs, stateDir, session := requestsFlags("list", errOut)
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if strings.TrimSpace(*session) == "" {
		return errors.New("requests list: -session zorunlu")
	}
	store, err := openRequestLog(*stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	list, err := store.List(ctx, *session)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tTUR\tZAMAN\tADAPTÖR\tMODEL\tMESAJ\tGİRİŞ\tÇIKIŞ\tÖNBELLEK O/Y\tYENİDEN\tSÜRE\tDURUM")
	for _, s := range list {
		fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%d\t%d\t%d\t%d/%d\t%d\t%s\t%s\n",
			s.Seq, s.TurnSeq, s.CreatedAt.Local().Format("2006-01-02 15:04:05"), adapterLabel(s.Adapter), s.Model, s.MessageCount,
			s.InputTokens, s.OutputTokens, s.CacheReadInputTokens, s.CacheCreationInputTokens,
			s.Retries, (time.Duration(s.DurationMs) * time.Millisecond).String(), summaryStatus(s))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, sessionCacheSummary(list))
	return err
}

// sessionCacheSummary totals the answered requests' input counters and the
// prompt-cache hit rate: cache_read / (input + cache_read + cache_creation),
// the share of the prompt served from the cache. "-" when nothing was counted.
func sessionCacheSummary(list []requestlog.Summary) string {
	var input, read, created int
	for _, s := range list {
		if !s.HasResponse || !s.OK {
			continue
		}
		input += s.InputTokens
		read += s.CacheReadInputTokens
		created += s.CacheCreationInputTokens
	}
	return fmt.Sprintf("oturum: %d istek, giriş %d, önbellek okuma/yazma %d/%d, isabet oranı %s",
		len(list), input, read, created, cacheHitRate(input, read, created))
}

func cacheHitRate(input, read, created int) string {
	total := input + read + created
	if total == 0 {
		return "-"
	}
	return fmt.Sprintf("%%%.1f", float64(read)*100/float64(total))
}

// adapterLabel shows a request recorded before adapters were (H2.1b) as "-"
// rather than as an empty column that would shift the table.
func adapterLabel(name string) string {
	if strings.TrimSpace(name) == "" {
		return "-"
	}
	return name
}

func summaryStatus(s requestlog.Summary) string {
	switch {
	case !s.HasResponse:
		return "yanıt yok"
	case s.OK:
		return s.StopReason
	default:
		return "hata (" + s.ErrorClass + "): " + firstLine(s.Error, 80)
	}
}

func runRequestsShow(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs, stateDir, session := requestsFlags("show", errOut)
	seq := fs.Int64("seq", 0, "isteğin oturum içi sırası, 1'den (zorunlu)")
	jsonOut := fs.Bool("json", false, "yeniden kurulan ProviderRequest'i JSON yaz")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if strings.TrimSpace(*session) == "" || *seq <= 0 {
		return errors.New("requests show: -session ve -seq (>= 1) zorunlu")
	}
	store, err := openRequestLog(*stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	req, err := store.Reconstruct(ctx, *session, *seq)
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(req)
	}
	adapter, err := store.Adapter(ctx, *session, *seq)
	if err != nil {
		return err
	}
	resp, respErr := store.Response(ctx, *session, *seq)
	if respErr != nil && !errors.Is(respErr, requestlog.ErrNotFound) {
		return respErr
	}
	writeRequestSummary(out, *session, *seq, adapter, req, resp, respErr == nil)
	return nil
}

func writeRequestSummary(out io.Writer, session string, seq int64, adapter string, req harness.ProviderRequest, resp harness.ResponseRecord, hasResp bool) {
	fmt.Fprintf(out, "oturum %s, istek %d\n", session, seq)
	fmt.Fprintf(out, "adaptör: %s\n", adapterLabel(adapter))
	fmt.Fprintf(out, "model: %s  max_tokens: %d\n", req.Model, req.MaxTokens)

	lines := strings.Split(req.System, "\n")
	fmt.Fprintf(out, "\nsistem prompt'u (%d bayt, %d satır):\n", len(req.System), len(lines))
	for i, l := range lines {
		if i == systemPreviewLines {
			fmt.Fprintf(out, "  ... (%d satır daha)\n", len(lines)-systemPreviewLines)
			break
		}
		fmt.Fprintf(out, "  | %s\n", l)
	}

	names := make([]string, len(req.Tools))
	for i, t := range req.Tools {
		names[i] = t.Name
	}
	fmt.Fprintf(out, "\naraçlar (%d): %s\n", len(req.Tools), strings.Join(names, ", "))
	if len(req.Images) > 0 {
		fmt.Fprintf(out, "görseller: %d\n", len(req.Images))
	}

	fmt.Fprintf(out, "\nmesajlar (%d):\n", len(req.Messages))
	for i, m := range req.Messages {
		detail := ""
		switch {
		case len(m.ToolCalls) > 0:
			calls := make([]string, len(m.ToolCalls))
			for j, c := range m.ToolCalls {
				calls[j] = c.Name
			}
			detail = "  -> " + strings.Join(calls, ", ")
		case m.Role == harness.RoleTool:
			detail = "  (" + m.ToolName + ")"
			if m.IsError {
				detail += " hata"
			}
		}
		fmt.Fprintf(out, "  %3d  %-9s %6d bayt%s\n", i+1, m.Role, len(m.Content), detail)
	}

	fmt.Fprintln(out)
	switch {
	case !hasResp:
		fmt.Fprintln(out, "yanıt: yok (sürüyor ya da süreç yarıda kaldı)")
	case resp.OK:
		fmt.Fprintf(out, "yanıt: %s, %d araç çağrısı, token giriş/çıkış %d/%d, önbellek o/y %d/%d, %d yeniden deneme, %s\n",
			resp.Result.StopReason, len(resp.Result.ToolCalls), resp.Result.InputTokens, resp.Result.OutputTokens,
			resp.Result.CacheReadInputTokens, resp.Result.CacheCreationInputTokens, resp.Retries, resp.Duration)
	default:
		fmt.Fprintf(out, "yanıt: hata (%s), %d yeniden deneme: %s\n", resp.ErrorClass, resp.Retries, firstLine(resp.Error, 200))
	}
}

func firstLine(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}
