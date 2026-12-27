// Command amadeus is the harness's own command line (Amadeus#20 Adım 12).
//
// Two subcommands, and they exist for two different reasons:
//
//   - chat: drives the native engine locally, with a live permission prompt on
//     the terminal. This is the thing wrapping a CLI could never do - `claude
//     -p` skips its own trust dialog in non-interactive mode and decides for
//     itself - so it only became possible once Amadeus owned the loop.
//   - mcp-serve: the stdio side of the bridge engine, forwarding a CLI's MCP
//     calls to the gateway so Claude runs its own loop against Amadeus's tools
//     and Amadeus's approval gate.
//
// The binary deliberately depends on no gateway for `chat`: an open-source
// user should be able to run it without a NestJS backend or desktop app anywhere,
// which is why the harness keeps its own history and memory stores under
// ~/.amadeus/harness rather than in the dashboard's database.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"amadeus/internal/secretenv"
)

// errSilent wraps an error that has already been reported to the user - a flag
// parse failure has printed its own usage, and repeating it adds noise.
type errSilent struct{ err error }

func (e errSilent) Error() string { return e.err.Error() }
func (e errSilent) Unwrap() error { return e.err }

func main() {
	// SIGINT cancels the run rather than killing the process outright, so a
	// paused approval gets written to disk and the conversation stays
	// resumable. A second Ctrl-C still ends things the hard way, because a
	// wedged run must always be escapable.
	// mcp-serve is long-lived and takes its token from the environment; keep
	// it out of the startup block (package secretenv). Its stdio survives the exec.
	if len(os.Args) > 1 && os.Args[1] == "mcp-serve" {
		secretenv.Init(func(f string, a ...any) { fmt.Fprintf(os.Stderr, "amadeus: "+f+"\n", a...) })
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, context.Canceled) {
			// Ctrl-C is not a failure.
			os.Exit(130)
		}
		var silent errSilent
		if !errors.As(err, &silent) {
			fmt.Fprintln(os.Stderr, "amadeus: "+err.Error())
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 {
		usage(out)
		return nil
	}
	switch args[0] {
	case "chat":
		return runChat(ctx, args[1:], in, out, errOut)
	case "mcp-serve":
		return runMCPServe(ctx, args[1:], in, out, errOut)
	case "requests":
		return runRequests(ctx, args[1:], out, errOut)
	case "perms":
		return runPerms(args[1:], out, errOut)
	case "hooks":
		return runHooks(args[1:], out, errOut)
	case "diagnose":
		return runDiagnose(ctx, args[1:], out, errOut)
	case "status", "agents", "tasks", "task", "approvals", "approve", "harness":
		return runControl(ctx, args[0], args[1:], out, errOut)
	case "help", "-h", "--help":
		usage(out)
		return nil
	case "version", "-v", "--version":
		fmt.Fprintln(out, version)
		return nil
	default:
		return fmt.Errorf("bilinmeyen komut %q - 'amadeus help' komutları listeler", args[0])
	}
}

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

func usage(out io.Writer) {
	fmt.Fprint(out, `amadeus - kendi harness'ının komut satırı

Kullanım:
  amadeus chat -agent <id> [-workdir <dir>] [-p "istem"]
      Native motoru yerel olarak çalıştırır. Araçlar izin isterken
      terminalde durur ve cevabı bekler.

  amadeus mcp-serve [-gateway <url>] [-session <id>]
      Köprü motorunun stdio ucu: bir CLI'ın MCP çağrılarını gateway'e
      taşır, böylece araçlar ve onay kapısı Amadeus'ta kalır.

  amadeus requests list -session <id> [-state-dir <dir>]
  amadeus requests show -session <id> -seq <n> [-json]
      Modele giden istek günlüğü (requests.db): oturumun istekleri ve
      herhangi birinin birebir yeniden kurulmuş hâli. Ağ kullanmaz.

  amadeus perms check [-mode ask|auto_risky|full_auto] [-workdir <dir>] -- <komut…>
  amadeus perms validate [-state-dir <dir>] [dosya]
      İzin kurallarını (rules.json) gateway olmadan dener: check bir komut
      için kara liste, kural ve mod kararını JSON yazar (kalıcı izinleri
      okumaz); validate geçersiz kuralları nedenleriyle listeler.

  amadeus hooks [-state-dir <dir>]
      Araçtan önce ve sonra çalışan kendi hook'larını (hooks.json) listeler: yüklenenler,
      yüklenmeyen girişler ve nedenleri. Hiçbir hook çalıştırmaz.

  amadeus diagnose
      Tanı paketini yazar: sürümler, servislerin durumu, günlüklerdeki hata
      türleri. Sohbet, bellek, ayar ve anahtar içermez; hiçbir yere göndermez.

  amadeus status [--json]
  amadeus agents [--json]
  amadeus tasks [--status <durum>] [--json]
  amadeus task show <id> [--json]
  amadeus task create -p <istem> [-agent <id>] [-runner <tür>] [--json]
  amadeus task cancel --yes <id> [--json]
  amadeus task review <id> (--accept|--reject) -evidence <kanıt> [--json]
  amadeus approvals [--json]
  amadeus approve <onay-id> -decision <once|session|always|deny> [--json]
  amadeus harness fork -session <id> [-turn <id>] [-new-session <id>] [--json]
      Dashboard ve gateway'in mevcut API'leri üzerinden sistemi yönetir.
      Bağlantı ve anahtarlar ortamdan; macOS'ta mevcut Amadeus runtime
      dosyası ile Anahtar Zinciri'nden okunur.

  amadeus help | version

Durum dizini varsayılan olarak ~/.amadeus (AMADEUS_HOME ile değiştirilir).
Her komutun kendi bayrakları için: amadeus <komut> -h
`)
}
