//go:build unix

package secretenv

import (
	"io"
	"os"
	"strconv"
	"syscall"
)

// deps are the process operations Init uses, injectable so the unit tests never
// exec or touch the real environment.
type deps struct {
	environ    func() []string
	setenv     func(k, v string) error
	unsetenv   func(k string) error
	executable func() (string, error)
	args       []string
	exec       func(path string, argv, env []string) error
	pipe       func() (r, w *os.File, err error)
	openFD     func(fd int) *os.File
	logf       func(format string, args ...any)
	// exit ends the process; injectable so tests can see a fatal transfer.
	exit func(code int)
}

// Init must be the first thing main does (before flag parsing and before any
// log line). A problem on the way out (no pipe, no exec) leaves the old
// behaviour (secrets stay in the environment) and says so in one log line. A
// transfer that arrived but cannot be read ends the process: it would
// otherwise run on without its secrets.
func Init(logf func(format string, args ...any)) {
	run(deps{
		environ:    os.Environ,
		setenv:     os.Setenv,
		unsetenv:   os.Unsetenv,
		executable: os.Executable,
		args:       os.Args,
		exec:       syscall.Exec,
		pipe:       osPipe,
		openFD:     func(fd int) *os.File { return os.NewFile(uintptr(fd), "amadeus-secrets") },
		logf:       logf,
		exit:       os.Exit,
	})
}

// osPipe makes a pipe whose descriptors do NOT close on exec, so the read end
// survives into the re-executed process. The write end is closed before the
// exec, and no other goroutine forks this early in main.
func osPipe() (*os.File, *os.File, error) {
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), "amadeus-secrets-r"), os.NewFile(uintptr(fds[1]), "amadeus-secrets-w"), nil
}

func lookup(environ []string, name string) (string, bool) {
	for _, e := range environ {
		if k, v, ok := cutEntry(e); ok && k == name {
			return v, true
		}
	}
	return "", false
}

func cutEntry(e string) (string, string, bool) {
	for i := 0; i < len(e); i++ {
		if e[i] == '=' {
			return e[:i], e[i+1:], true
		}
	}
	return "", "", false
}

func run(d deps) {
	environ := d.environ()
	if v, _ := lookup(environ, EnvReexec); v == "0" {
		return
	}
	if fdText, ok := lookup(environ, EnvFD); ok {
		if !hasSecret(environ) {
			restore(d, fdText)
			return
		}
		// Our own re-exec removes every secret from the environment, so a
		// marker next to one was planted from outside. Drop it and re-exec as
		// usual: the secrets still leave the startup environment, and the
		// process that follows sees a marker with no secret beside it.
		_ = d.unsetenv(EnvFD)
		d.logf("sır ortamı: dışarıdan gelen aktarım işaretçisi atıldı")
		environ = d.environ()
	}
	secrets, rest := split(environ)
	if len(secrets) == 0 {
		return
	}
	payload := encode(secrets)
	if len(payload) > MaxPayload {
		d.logf("sır ortamı: sırlar boyut sınırını aşıyor (%d bayt); süreç ortamında kalıyor", len(payload))
		return
	}
	r, w, err := d.pipe()
	if err != nil {
		d.logf("sır ortamı: sır borusu açılamadı (%s); sırlar süreç ortamında kalıyor", describe(err))
		return
	}
	if _, err := w.Write(payload); err != nil {
		_ = w.Close()
		_ = r.Close()
		d.logf("sır ortamı: sırlar boruya yazılamadı (%s); süreç ortamında kalıyor", describe(err))
		return
	}
	_ = w.Close()
	exe, err := d.executable()
	if err != nil {
		_ = r.Close()
		d.logf("sır ortamı: çalıştırılabilir yol bulunamadı (%s); sırlar süreç ortamında kalıyor", describe(err))
		return
	}
	env := append(rest, EnvFD+"="+strconv.Itoa(int(r.Fd())))
	err = d.exec(exe, d.args, env)
	if err == nil {
		return // only a fake exec returns
	}
	// Only reached when the exec failed.
	_ = r.Close()
	d.logf("sır ortamı: temiz ortamla yeniden başlatılamadı (%s); sırlar süreç ortamında kalıyor", describe(err))
}

func hasSecret(environ []string) bool {
	secrets, _ := split(environ)
	return len(secrets) > 0
}

// restore runs in the re-executed process: read the secrets, close the
// descriptor, put them back into the in-process environment only. Any failure
// is fatal (see fail).
func restore(d deps, fdText string) {
	// Dropped first so a failed read still leaves no marker behind.
	_ = d.unsetenv(EnvFD)
	fd, err := strconv.Atoi(fdText)
	if err != nil || fd < 3 {
		fail(d, "sır borusu numarası geçersiz")
		return
	}
	f := d.openFD(fd)
	if f == nil {
		fail(d, "sır borusu açılamadı")
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxPayload+1))
	_ = f.Close()
	if err != nil {
		fail(d, "sır borusu okunamadı ("+describe(err)+")")
		return
	}
	pairs := decode(data)
	if len(pairs) == 0 {
		fail(d, "sır borusu boş ya da bozuk")
		return
	}
	n := 0
	for _, s := range pairs {
		if d.setenv(s[0], s[1]) == nil {
			n++
		}
	}
	d.logf("sır ortamı: %d sır başlangıç ortamından süreç içi ortama taşındı", n)
}

// fail stops the process with a message that never carries a value.
func fail(d deps, why string) {
	d.logf("sır ortamı: %s; sırlar yüklenemedi, süreç durduruluyor", why)
	d.exit(1)
}
