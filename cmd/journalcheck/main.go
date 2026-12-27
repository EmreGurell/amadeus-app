// Command journalcheck compares the backend's saved chat transcripts with the
// gateway's shadow chat journal and reports, per conversation, only counts and
// ids. It is read-only (GET requests only) and never prints message text, a
// token or a server address, so its output is safe on a screen recording.
//
// It is a command rather than a gateway endpoint because the two sides live in
// separate processes with separate credentials: the gateway has no access to
// the backend's database, and a diagnostic endpoint there would need a backend
// token it does not otherwise hold. A client can also check a remote server
// from here without changing what that server runs.
//
// Tokens come from AMADEUS_GATEWAY_TOKEN (or AMADEUS_TOKEN) and
// AMADEUS_BACKEND_TOKEN, never from flags, so they stay out of shell history.
//
// Exit status: 0 no difference, 1 differences found, 2 the check could not run.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"amadeus/internal/chatjournal"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

const maxListed = 10

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("journalcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	gateway := fs.String("gateway", "http://127.0.0.1:8080", "gateway adresi")
	backend := fs.String("backend", "http://127.0.0.1:3100", "backend adresi")
	sessions := fs.String("session", "", "yalnız bu backend oturum kimlikleri (virgülle); boşsa hepsi")
	onlyDiff := fs.Bool("only-diff", false, "yalnız fark olan sohbetleri yaz (toplam yine hepsini sayar)")
	page := fs.Int("page", 500, "defter sayfa boyutu (1-1000)")
	timeout := fs.Duration("timeout", 30*time.Second, "tek istek zaman aşımı")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *page < 1 || *page > 1000 {
		fmt.Fprintln(stderr, "-page 1 ile 1000 arasında olmalı")
		return 2
	}
	gatewayToken := getenv("AMADEUS_GATEWAY_TOKEN")
	if gatewayToken == "" {
		gatewayToken = getenv("AMADEUS_TOKEN")
	}
	backendToken := getenv("AMADEUS_BACKEND_TOKEN")
	if backendToken == "" {
		fmt.Fprintln(stderr, "AMADEUS_BACKEND_TOKEN tanımlı değil")
		return 2
	}
	client := &http.Client{Timeout: *timeout}

	ids, err := wantedSessions(ctx, client, *backend, backendToken, *sessions)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	var total struct{ conversations, differing, errors, prefix, open, truncated int }
	for _, id := range ids {
		name := "chat-" + strconv.FormatInt(id, 10)
		items, err := backendMessages(ctx, client, *backend, backendToken, id)
		var rows []chatjournal.Row
		var reset string
		if err == nil {
			rows, reset, err = journalRows(ctx, client, *gateway, gatewayToken, name, *page)
		}
		if err == errJournalOff || ctx.Err() != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		total.conversations++
		if err != nil {
			total.errors++
			fmt.Fprintf(stdout, "%s  HATA: %v\n", name, err)
			continue
		}
		var res *result
		if reset != "" {
			res = &result{conversation: name, backendItems: len(items), reset: reset}
		} else {
			res = compare(name, items, rows)
		}
		total.prefix += res.prefix
		total.open += len(res.open)
		total.truncated += res.truncated
		if res.diffs() > 0 {
			total.differing++
		}
		if res.diffs() > 0 || !*onlyDiff {
			writeResult(stdout, res)
		}
	}

	fmt.Fprintf(stdout, "toplam: sohbet=%d farklı=%d hata=%d önek=%d açık-tur=%d kesik=%d\n",
		total.conversations, total.differing, total.errors, total.prefix, total.open, total.truncated)
	switch {
	case total.errors > 0:
		return 2
	case total.differing > 0:
		return 1
	}
	return 0
}

func wantedSessions(ctx context.Context, client *http.Client, base, token, flagValue string) ([]int64, error) {
	if strings.TrimSpace(flagValue) == "" {
		ids, err := listBackendSessions(ctx, client, base, token)
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		return ids, err
	}
	var ids []int64
	for _, part := range strings.Split(flagValue, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id < 1 {
			return nil, fmt.Errorf("-session değeri geçersiz: %q", part)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func writeResult(w io.Writer, r *result) {
	status := "OK"
	if r.diffs() > 0 {
		status = "FARK"
	}
	if r.reset != "" {
		fmt.Fprintf(w, "%s  backend=%d  defter=okunamadı(%s)  %s\n", r.conversation, r.backendItems, r.reset, status)
		return
	}
	fmt.Fprintf(w, "%s  backend=%d defter=%d  eşleşen=%d önek=%d yalnız-backend=%d yalnız-defter=%d sıra-farkı=%d tur-öğe-farkı=%d açık-tur=%d kesik=%d gap=%d onay=%d onay-bekleyen=%d hata-farkı=%d hata-belirsiz=%d durdurma=backend:%d/defter:%d%s  %s\n",
		r.conversation, r.backendItems, r.journalRows, r.matched, r.prefix, len(r.onlyBackend), len(r.onlyJournal),
		r.orderDiff, len(r.itemDiff), len(r.open), r.truncated, r.gaps,
		r.approvals, r.approvalPending, len(r.errorDiff), len(r.errorUnclear), r.stopBackend, r.stopJournal, r.historyField(), status)
	for _, list := range []struct {
		label string
		ids   []string
	}{{"yalnız-backend", r.onlyBackend}, {"yalnız-defter", r.onlyJournal}, {"açık-tur", r.open}, {"tur-öğe-farkı", r.itemDiff}, {"hata-farkı", r.errorDiff}, {"hata-belirsiz", r.errorUnclear}} {
		if len(list.ids) == 0 {
			continue
		}
		shown := list.ids
		more := ""
		if len(shown) > maxListed {
			more = fmt.Sprintf(" +%d daha", len(shown)-maxListed)
			shown = shown[:maxListed]
		}
		fmt.Fprintf(w, "    %s: %s%s\n", list.label, strings.Join(shown, ", "), more)
	}
}
