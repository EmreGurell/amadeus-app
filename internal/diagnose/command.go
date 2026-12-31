package diagnose

// `amadeus diagnose` (H9.4): the diagnostics file, on stdout. The desktop's
// "Tanı paketi" runs it and saves what it prints. The packaged app has no
// amadeus command; its gateway answers to the same word.

import (
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"os/user"
	"time"

	"amadeus/internal/clipath"
	"amadeus/internal/envfilter"
)

// Command is the command line: args are what follows the word diagnose.
func Command(ctx context.Context, version string, args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("diagnose", flag.ContinueOnError)
	flags.SetOutput(errOut)
	app := flags.String("app-version", "", "masaüstü uygulamasının sürümü")
	gateway := flags.String("gateway", "http://127.0.0.1:8080", "gateway adresi")
	backend := flags.String("backend", "http://127.0.0.1:3100", "backend adresi")
	packaged := flags.Bool("packaged", false, "yayımlanan uygulamanın klasörlerine bak")
	if err := flags.Parse(args); err != nil {
		return UsageError{err}
	}
	if flags.NArg() > 0 {
		return errors.New("kullanım: amadeus diagnose [-app-version <sürüm>]")
	}
	for _, u := range []string{*gateway, *backend} {
		if !onThisMachine(u) {
			return errors.New("diagnose yalnız bu bilgisayardaki servislere bakar (127.0.0.1, localhost)")
		}
	}
	// An app that is already running does not see what was installed since.
	clipath.Refresh()
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	var names []string
	if u, err := user.Current(); err == nil {
		names = append(names, u.Username, u.Name)
	}
	if h, err := os.Hostname(); err == nil {
		names = append(names, h)
	}
	return Write(ctx, out, Config{Now: time.Now(), Home: home, AppVersion: *app, Packaged: *packaged, Version: version,
		GatewayURL: *gateway, BackendURL: *backend, Names: names,
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			cmd := envfilter.CommandContext(ctx, name, args...)
			cmd.WaitDelay = time.Second
			data, err := cmd.Output()
			return string(data), err
		}})
}

// UsageError has been told to the person by the flag package.
type UsageError struct{ error }

func (e UsageError) Unwrap() error { return e.error }

func onThisMachine(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}
