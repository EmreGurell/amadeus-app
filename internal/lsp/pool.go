package lsp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"amadeus/internal/harness/sandbox"
)

// What a call can say instead of an answer. The texts are what the person's
// model reads.
var (
	ErrUnsupported = errors.New("bu dosya türü desteklenmiyor")
	ErrNotReady    = errors.New("dil sunucusu henüz hazır değil, birazdan tekrar dene")
	ErrBusy        = errors.New("iki dil sunucusu da meşgul, birazdan tekrar dene")
	ErrCrashed     = errors.New("dil sunucusu çöktü; sonraki çağrıda yeniden açılır")
	ErrTimeout     = errors.New("dil sunucusu 60 sn içinde cevap vermedi")
	ErrNoDiag      = errors.New("dil sunucusu bu dosyanın tanılamasını veremedi; hata olmadığı söylenemez")
	ErrPoolClosed  = errors.New("dil sunucuları kapatıldı")
)

// Config is the pool's settings; zero values take the defaults of the brief.
type Config struct {
	// Dir is the managed directory (manifest.json, programs, cache/).
	Dir string
	// LoadManifest reads the manifest; nil is LoadManifest.
	LoadManifest func(dir string) (Manifest, error)
	// Start starts a server process; nil means the caged Launcher is needed.
	Start func(StartSpec) (*Process, error)
	// CageOK says whether a cage can be built here (sandbox.Available).
	CageOK func() (bool, string)

	MaxServers  int           // 2
	IdleTimeout time.Duration // 10 min
	SweepEvery  time.Duration // 30 s
	CallTimeout time.Duration // 60 s
	InitTimeout time.Duration // 60 s
	CacheLimit  int64         // 2 GiB
	CrashLimit  int           // 3 crashes in a row
	CrashWait   time.Duration // 5 min
	Now         func() time.Time
	// RemoveAll deletes a cache directory; nil is os.RemoveAll (a test seam).
	RemoveAll func(string) error
}

func (c *Config) defaults() {
	if c.LoadManifest == nil {
		c.LoadManifest = LoadManifest
	}
	if c.CageOK == nil {
		c.CageOK = sandbox.Available
	}
	if c.MaxServers <= 0 {
		c.MaxServers = 2
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 10 * time.Minute
	}
	if c.SweepEvery <= 0 {
		c.SweepEvery = 30 * time.Second
	}
	if c.CallTimeout <= 0 {
		c.CallTimeout = 60 * time.Second
	}
	if c.InitTimeout <= 0 {
		c.InitTimeout = 60 * time.Second
	}
	if c.CacheLimit <= 0 {
		c.CacheLimit = CacheLimit
	}
	if c.CrashLimit <= 0 {
		c.CrashLimit = 3
	}
	if c.CrashWait <= 0 {
		c.CrashWait = 5 * time.Minute
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.RemoveAll == nil {
		c.RemoveAll = os.RemoveAll
	}
	if c.Start == nil {
		c.Start = func(StartSpec) (*Process, error) { return nil, errors.New("lsp: no launcher configured") }
	}
}

type crashState struct {
	n            int
	blockedUntil time.Time
}

// Pool keeps at most MaxServers language servers, one per (language, root).
type Pool struct {
	cfg Config

	mu      sync.Mutex
	servers map[key]*server
	crashes map[key]*crashState
	// Cache directories the prune is deleting (a closed channel when done) and
	// those of servers that are shutting down: neither can be given to a
	// server or to the prune (guarded by mu, with servers).
	removing map[string]chan struct{}
	stopping map[string]int
	closed   bool
	stop     chan struct{}
	wg       sync.WaitGroup
	// base is the context of the background warm-ups (H8.4b): a turn's context
	// does not bound them, Close cancels it.
	base context.Context
	// warmBlocked: a server a warm-up opened died before it answered; no other
	// warm-up of that project until then (guarded by mu).
	warmBlocked map[key]time.Time
	cancelBase  context.CancelFunc
}

// NewPool starts the idle sweeper. Close it when the gateway stops.
func NewPool(cfg Config) *Pool {
	cfg.defaults()
	p := &Pool{cfg: cfg, servers: map[key]*server{}, crashes: map[key]*crashState{}, removing: map[string]chan struct{}{}, stopping: map[string]int{}, stop: make(chan struct{})}
	p.warmBlocked = map[key]time.Time{}
	p.base, p.cancelBase = context.WithCancel(context.Background())
	p.wg.Add(1)
	go p.sweep()
	return p
}

// ReadRoots are the directories a result line may be read from outside the
// working directory: the Go root (the standard library), the module cache and
// TypeScript's lib directory. Nothing is returned without a manifest.
func (p *Pool) ReadRoots() []string {
	m, err := p.cfg.LoadManifest(p.cfg.Dir)
	if err != nil {
		return nil
	}
	var roots []string
	if real, err := filepath.EvalSymlinks(m.Go.Go); err == nil && filepath.Base(filepath.Dir(real)) == "bin" {
		roots = append(roots, filepath.Dir(filepath.Dir(real)))
	}
	if m.Go.Go != "" {
		roots = append(roots, goModCache(os.Getenv))
	}
	if real, err := filepath.EvalSymlinks(m.TypeScript.Tsserver); err == nil {
		roots = append(roots, filepath.Dir(real))
	}
	return roots
}

// Dir is the managed directory.
func (p *Pool) Dir() string { return p.cfg.Dir }

// Servers is how many servers are open now (tests, status).
func (p *Pool) Servers() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.servers)
}

func (p *Pool) sweep() {
	defer p.wg.Done()
	t := time.NewTicker(p.cfg.SweepEvery)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
		}
		now := p.cfg.Now()
		var idle []*server
		p.mu.Lock()
		for k, s := range p.servers {
			if s.busy == 0 && now.Sub(s.lastUsed) >= p.cfg.IdleTimeout {
				p.detachLocked(k, s)
				idle = append(idle, s)
			}
		}
		p.mu.Unlock()
		p.closeAll(idle)
	}
}

// detachLocked takes s out of the pool to be shut down (p.mu held). Its cache
// directory stays untouchable until closeAll has seen the process end.
func (p *Pool) detachLocked(k key, s *server) {
	delete(p.servers, k)
	p.stopping[s.spec.CacheDir]++
}

// closeAll shuts down servers that detachLocked took out of the pool.
func (p *Pool) closeAll(list []*server) {
	var wg sync.WaitGroup
	for _, s := range list {
		wg.Add(1)
		go func(s *server) {
			defer wg.Done()
			s.shutdown()
			touchUsed(s.spec.CacheDir, p.cfg.Now())
			p.mu.Lock()
			if p.stopping[s.spec.CacheDir]--; p.stopping[s.spec.CacheDir] <= 0 {
				delete(p.stopping, s.spec.CacheDir)
			}
			p.mu.Unlock()
		}(s)
	}
	wg.Wait()
}

// claimCache is the prune's door to a cache directory: refused while a server
// uses it, is opening on it or is shutting down on it; otherwise the directory
// is marked as being deleted until release runs (acquire waits on the mark).
// Only the marking takes p.mu; the deletion happens outside it.
func (p *Pool) claimCache(path string) (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.stopping[path] > 0 || p.removing[path] != nil {
		return nil, false
	}
	for _, s := range p.servers {
		if s.spec.CacheDir == path {
			return nil, false
		}
	}
	done := make(chan struct{})
	p.removing[path] = done
	return func() {
		p.mu.Lock()
		delete(p.removing, path)
		p.mu.Unlock()
		close(done)
	}, true
}

// prune is one cache budget pass.
func (p *Pool) prune() { pruneCache(p.cfg.Dir, p.cfg.CacheLimit, p.claimCache, p.cfg.RemoveAll) }

// Close stops every server (the whole process group of each) and the sweeper.
// Calls after it fail with ErrPoolClosed.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.stop)
	p.cancelBase()
	var all []*server
	for k, s := range p.servers {
		p.detachLocked(k, s)
		all = append(all, s)
	}
	p.mu.Unlock()
	p.closeAll(all)
	p.wg.Wait()
}

// serverExited is called once per server when its process is gone.
func (p *Pool) serverExited(s *server, crashed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.servers[s.k] == s {
		delete(p.servers, s.k)
	}
	if !crashed || p.closed {
		return
	}
	if s.byWarmUp && !s.isWarmed() {
		// Nobody asked for this server: its crash is not held against the calls
		// of the tool, only against the next warm-ups.
		p.warmBlocked[s.k] = p.cfg.Now().Add(p.cfg.CrashWait)
		return
	}
	cs := p.crashes[s.k]
	if cs == nil {
		cs = &crashState{}
		p.crashes[s.k] = cs
	}
	cs.n++
	if cs.n >= p.cfg.CrashLimit {
		cs.n = 0
		cs.blockedUntil = p.cfg.Now().Add(p.cfg.CrashWait)
	}
}

func (p *Pool) served(k key) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cs := p.crashes[k]; cs != nil {
		cs.n = 0
	}
}

// acquire returns the server of k, started if needed, marked busy until the
// returned release runs. A server that needs a cache directory the prune is
// deleting waits (without any lock) for the deletion to end.
func (p *Pool) acquire(ctx context.Context, k key, m Manifest, o runOpts) (*server, func(), error) {
	for {
		s, victim, fresh, wait, err := p.acquireLocked(k, m, o)
		if wait != nil {
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		if err != nil {
			return nil, nil, err
		}
		if victim != nil {
			p.closeAll([]*server{victim})
		}
		if fresh {
			if err := os.MkdirAll(s.spec.CacheDir, 0o700); err == nil {
				touchUsed(s.spec.CacheDir, p.cfg.Now())
			}
			go s.start()
		}
		release := func() {
			p.mu.Lock()
			s.busy--
			if o.warm {
				s.warming = false // it failed or the server is warm now: a later edit may try again
			}
			s.lastUsed = p.cfg.Now()
			p.mu.Unlock()
		}
		return s, release, nil
	}
}

// acquireLocked does the pool's bookkeeping under p.mu. The returned wait is a
// channel to wait on before trying again (the directory is being deleted).
func (p *Pool) acquireLocked(k key, m Manifest, o runOpts) (s *server, victim *server, fresh bool, wait chan struct{}, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil, false, nil, ErrPoolClosed
	}
	if cs := p.crashes[k]; cs != nil && p.cfg.Now().Before(cs.blockedUntil) {
		left := cs.blockedUntil.Sub(p.cfg.Now()).Round(time.Second)
		return nil, nil, false, nil, fmt.Errorf("dil sunucusu üst üste %d kez çöktü; %v sonra tekrar denenir", p.cfg.CrashLimit, left)
	}
	s = p.servers[k]
	if s != nil && s.dead() {
		delete(p.servers, k)
		s = nil
	}
	// A call after an edit takes only a server that is warm and idle; a
	// warm-up takes only a server nobody warmed yet (once per server).
	if o.hotOnly && (s == nil || s.busy > 0 || !s.isWarmed()) {
		return nil, nil, false, nil, errCold
	}
	if o.warm && (p.cfg.Now().Before(p.warmBlocked[k]) || s != nil && (s.warming || s.isWarmed())) {
		return nil, nil, false, nil, errCold
	}
	if s == nil {
		cacheDir := cacheDirFor(p.cfg.Dir, k.lang, k.root)
		if ch := p.removing[cacheDir]; ch != nil {
			return nil, nil, false, ch, nil
		}
		if o.warm && len(p.servers) >= p.cfg.MaxServers {
			// No place: a warm-up never closes another project's server.
			return nil, nil, false, nil, errCold
		}
		if len(p.servers) >= p.cfg.MaxServers {
			for _, c := range p.servers {
				if c.busy == 0 && (victim == nil || c.lastUsed.Before(victim.lastUsed)) {
					victim = c
				}
			}
			if victim == nil {
				return nil, nil, false, nil, ErrBusy
			}
			p.detachLocked(victim.k, victim)
		}
		spec := StartSpec{Lang: k.lang, Root: k.root, Dir: p.cfg.Dir, CacheDir: cacheDir, Manifest: m}
		s = newServer(p, k, spec)
		p.servers[k] = s
		s.byWarmUp = o.warm
		fresh = true
		// The new server is in the map: the prune cannot claim its directory.
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.prune()
		}()
	}
	if o.warm {
		s.warming = true
	}
	s.busy++
	s.lastUsed = p.cfg.Now()
	return s, victim, fresh, nil, nil
}

// Input is one call's target.
type Input struct {
	WorkRoot string // the working directory
	// Ceiling is the root that holds Path (the working directory or a granted
	// extra root): the root search never leaves it. Empty: WorkRoot.
	Ceiling string
	Path    string // absolute, already checked by the tool
	Line    int    // 1-based
	Symbol  string
	// Text is the file's content when the caller already read it (through
	// ReadRegular, from the very path it resolved); the pool then reads nothing.
	Text     string
	HaveText bool
	// WantScope asks, for a TypeScript or JavaScript file, whether a tsconfig
	// covers it (Report.Inferred); a server that cannot say fails the call.
	WantScope bool
}

const maxOpenFile = 8 << 20

// runOpts shapes a call. The zero value is a plain tool call.
type runOpts struct {
	// timeout bounds the call; zero is Config.CallTimeout.
	timeout time.Duration
	// hotOnly: only a warm server with nothing to do; none is ever started.
	hotOnly bool
	// warm: a background warm-up; no server is closed for it, and a server is
	// warmed once.
	warm bool
}

// errCold is the answer of a hotOnly call that found no hot server, and of a
// warm-up that has nothing to do (internal).
var errCold = errors.New("lsp: no hot server")

// run is the shared body of the three operations.
func (p *Pool) run(parent context.Context, in Input, needSymbol bool, op func(ctx context.Context, s *server, path string, pos Position) error) error {
	return p.runWith(parent, in, needSymbol, runOpts{}, op)
}

func (p *Pool) runWith(parent context.Context, in Input, needSymbol bool, o runOpts, op func(ctx context.Context, s *server, path string, pos Position) error) error {
	lang, langID, ok := LangFor(in.Path)
	if !ok {
		return ErrUnsupported
	}
	if ok, why := p.cfg.CageOK(); !ok {
		return fmt.Errorf("LSP aracı çalışmaz: kafes kurulamıyor (%s), kafessiz çalışma yolu yok", why)
	}
	m, err := p.cfg.LoadManifest(p.cfg.Dir)
	if err != nil {
		return err
	}
	if err := m.Check(lang, p.cfg.Dir, in.WorkRoot); err != nil {
		return err
	}
	text := in.Text
	if !in.HaveText {
		data, err := ReadRegular(in.Path, maxOpenFile)
		if err != nil {
			if errors.Is(err, ErrNotRegular) || errors.Is(err, ErrFileTooLarge) {
				return errors.New("dosya düzenli değil ya da çok büyük (üst sınır 8 MiB)")
			}
			return err
		}
		text = string(data)
	}
	var pos Position
	if needSymbol {
		if pos, err = Locate(text, in.Line, in.Symbol); err != nil {
			return err
		}
	}
	ceiling := in.Ceiling
	if ceiling == "" {
		ceiling = in.WorkRoot
	}
	k := key{lang: lang, root: FindRoot(lang, in.Path, ceiling)}

	timeout := o.timeout
	if timeout <= 0 {
		timeout = p.cfg.CallTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	s, release, err := p.acquire(ctx, k, m, o)
	if err != nil {
		return err
	}
	defer release()
	if err := p.within(ctx, parent, s, func() error {
		select {
		case <-s.ready:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := s.initFailure(); err != nil {
			return err
		}
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() { <-s.sem }()
		s.syncWatched(ctx, k)
		if err := s.open(ctx, in.Path, langID, text); err != nil {
			return err
		}
		defer s.closeDoc(in.Path)
		return op(ctx, s, in.Path, pos)
	}); err != nil {
		return err
	}
	s.mu.Lock()
	s.warmed = true
	s.mu.Unlock()
	p.served(k)
	return nil
}

// within runs f and turns what went wrong into what the model should read.
func (p *Pool) within(ctx, parent context.Context, s *server, f func() error) error {
	err := f()
	if err == nil {
		return nil
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	s.mu.Lock()
	exited, warmed := s.exited, s.warmed
	s.mu.Unlock()
	switch {
	case errors.Is(err, ErrNoDiag) || errors.Is(err, ErrNotReady):
		return err
	case ctx.Err() != nil:
		if !warmed {
			return ErrNotReady
		}
		return ErrTimeout
	case exited || IsConnectionError(err):
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			return ErrPoolClosed
		}
		// The connection can end a moment before the process is reaped: the next
		// call must not be handed this server.
		s.mu.Lock()
		s.broken = true
		s.mu.Unlock()
		return ErrCrashed
	}
	return err
}

func (s *server) initFailure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initErr != nil {
		return fmt.Errorf("dil sunucusu açılamadı: %v", s.initErr)
	}
	return nil
}
