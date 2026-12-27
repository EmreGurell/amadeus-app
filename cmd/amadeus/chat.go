package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/requestlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/receipt"
	"amadeus/internal/taskmodels"
)

// chatOptions is everything `amadeus chat` was told.
type chatOptions struct {
	agentID     string
	accountID   string
	workDir     string
	model       string
	sessionID   string
	prompt      string
	preApproved stringList
	maxTurns    int
	// approvalMode overrides the agent's own approval policy for this run.
	// Empty keeps whatever the agent says.
	approvalMode string
	// usageOut is where a one-shot native run leaves its usage summary.
	usageOut string

	stateDir      string
	accountsPath  string
	agentsPath    string
	secretsDir    string
	configBaseDir string
	// *Explicit records that the user named the path themselves, which turns
	// off the cache-before-file fallback for it.
	accountsExplicit bool
	agentsExplicit   bool

	noColor   bool
	noHistory bool
	// noProjectInstructions keeps the native loop from reading the working
	// directory's AGENTS.md / CLAUDE.md (benchmarks, debugging).
	noProjectInstructions bool
}

// stringList collects a repeatable flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error {
	if v = strings.TrimSpace(v); v != "" {
		*l = append(*l, v)
	}
	return nil
}

func newChatFlags(opts *chatOptions, out io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	fs.SetOutput(out)

	home := amadeusHome()
	fs.StringVar(&opts.agentID, "agent", "", "çalıştırılacak ajanın id'si (zorunlu)")
	fs.StringVar(&opts.accountID, "account", "", "hesabı sabitle - boşsa ajanın kendi hesabı, sonra markasının ilk aktif hesabı")
	fs.StringVar(&opts.workDir, "workdir", "", "araçların içinde kalacağı kök dizin (varsayılan: bulunulan dizin)")
	fs.StringVar(&opts.model, "model", "", "hesabın modelini bu oturum için ez")
	fs.StringVar(&opts.sessionID, "session", "", "oturum kimliği - bekleyen bir onay bu kimlikle diske yazılır (varsayılan: üretilir)")
	fs.StringVar(&opts.prompt, "p", "", "tek seferlik istem: çalıştır, cevabı yaz, çık (REPL açılmaz)")
	fs.Var(&opts.preApproved, "pre-approve", "önceden izin verilen imza, tekrarlanabilir (ör. -pre-approve 'Bash:go test')")
	fs.IntVar(&opts.maxTurns, "max-turns", 0, "tur sınırını ez (0 = harness varsayılanı)")
	fs.StringVar(&opts.approvalMode, "approval-mode", "", "onay modunu bu çalıştırma için ez: ask, auto_risky veya full_auto (boşsa ajanın kendi modu)")
	fs.StringVar(&opts.usageOut, "usage-out", "", "-p ile tek seferlik native çalıştırma bitince kullanım özetini (JSON) bu dosyaya atomik yaz")

	fs.StringVar(&opts.stateDir, "state-dir", filepath.Join(home, "harness"), "harness'ın kendi durumu: history.db, requests.db, memory/, spill/, checkpoints/, media/, allowlist.json, approvals.jsonl, pending/")
	fs.StringVar(&opts.accountsPath, "accounts", filepath.Join(home, "accounts.yaml"), "hesap tablosu")
	fs.StringVar(&opts.agentsPath, "agents", filepath.Join(home, "agents.yaml"), "ajan tablosu")
	fs.StringVar(&opts.secretsDir, "secrets-dir", filepath.Join(home, "secrets"), "hesabın secret_ref'inin adlandırdığı dosyaların bulunduğu dizin")
	fs.StringVar(&opts.configBaseDir, "accounts-config-base-dir", filepath.Join(home, accounts.DefaultConfigBaseDir), "her hesabın kendi CLI config dizininin (CLAUDE_CONFIG_DIR/CODEX_HOME) <taban>/<hesap_id> olarak türetildiği taban dizin")

	fs.BoolVar(&opts.noColor, "no-color", false, "ANSI renk kodlarını kapat (terminal değilse zaten kapalı)")
	fs.BoolVar(&opts.noHistory, "no-history", false, "bu konuşmayı geçmiş deposuna, istek günlüğüne (requests.db), spill/ ve checkpoints/ dizinlerine yazma - Recall aracı ve /geri-al da devre dışı kalır")
	fs.BoolVar(&opts.noProjectInstructions, "no-project-instructions", false, "native motorda çalışma dizinindeki AGENTS.md / CLAUDE.md'yi sistem prompt'una katma (benchmark ve hata ayıklama; bridge motorunda etkisiz, CLI kendi dosyasını okur)")
	return fs
}

// amadeusHome is where a standalone `amadeus` keeps its state.
//
// The single-binary case is the one that matters here: the open-source user
// runs `amadeus chat` without a gateway, a NestJS backend or desktop app
// anywhere, so the defaults have to point at a real place rather than at
// whatever directory they happened to be standing in.
func amadeusHome() string {
	if dir := strings.TrimSpace(os.Getenv("AMADEUS_HOME")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".amadeus"
	}
	return filepath.Join(home, ".amadeus")
}

func runChat(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	var opts chatOptions
	fs := newChatFlags(&opts, errOut)
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	// A path the user typed is the path the user gets. The gateway's
	// cache-before-file precedence exists because the dashboard is its source
	// of truth; here it produced a silent surprise - `-agents agents.yaml`
	// loaded agents.cache.yaml instead, and three of four agents came back
	// "unknown" (found verifying AC 8, 2026-09-03).
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "accounts":
			opts.accountsExplicit = true
		case "agents":
			opts.agentsExplicit = true
		}
	})
	if opts.agentID == "" {
		return fmt.Errorf("-agent zorunlu (kullanılabilir ajanlar için: amadeus chat -agent ? ...)")
	}
	opts.approvalMode = strings.TrimSpace(opts.approvalMode)
	if !agents.ValidApprovalMode(agents.ApprovalMode(opts.approvalMode)) {
		return fmt.Errorf("-approval-mode %q geçersiz (ask, auto_risky veya full_auto olmalı)", opts.approvalMode)
	}
	if opts.usageOut != "" && opts.prompt == "" {
		return fmt.Errorf("-usage-out yalnız -p ile tek seferlik çalıştırmada kullanılabilir")
	}
	if opts.workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bulunulan dizin okunamadı: %w", err)
		}
		opts.workDir = wd
	}
	if opts.sessionID == "" {
		opts.sessionID = newSessionID()
	}

	// A hangup (the terminal closed) ends the run like Ctrl-C does - through
	// the context - so it returns the normal way and closeDeps runs every
	// closer: background jobs (H2.4, their own process groups, they would
	// outlive the terminal), the request log, history. Registered here for
	// chat only, not in main's list: mcp-serve and the control commands keep
	// the default SIGHUP action.
	ctx, stopHangup := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stopHangup()

	// Every writer in this command goes through one serialized destination -
	// the bridge engine prints from HTTP handler goroutines as well as this
	// one. Style detection still looks at the ORIGINAL writer, since the
	// wrapper is not the *os.File a terminal check needs.
	st := newStyle(out, opts.noColor)
	out = newSyncWriter(out)
	reader := bufio.NewReader(in)

	deps, closeDeps, err := buildChatDeps(ctx, &opts, reader, out, st, errOut)
	if err != nil {
		return err
	}
	defer closeDeps()

	req := engine.Request{
		SessionID:   opts.sessionID,
		AgentID:     opts.agentID,
		AccountID:   opts.accountID,
		WorkDir:     opts.workDir,
		Model:       opts.model,
		PreApproved: opts.preApproved,
		MaxTurns:    opts.maxTurns,

		ApprovalMode: agents.ApprovalMode(opts.approvalMode),

		SkipInstructionFiles: opts.noProjectInstructions,
	}
	// The person at this terminal answers the model's questions too (H2.9b).
	if q, ok := deps.Asker.(tools.Questioner); ok {
		req.Questioner = q
	}
	agent, account, mode, err := deps.Resolve(req)
	if err != nil {
		return err
	}
	// The bridge engine builds its own request (bridge.go) and neither takes
	// the override nor reports usage; accepting the flags there would drop them
	// without a word.
	if mode == agents.EngineBridge {
		if opts.usageOut != "" {
			return fmt.Errorf("-usage-out köprü motorunda desteklenmiyor (%s ajanı bridge motorunda)", agent.ID)
		}
		if opts.approvalMode != "" {
			return fmt.Errorf("-approval-mode köprü motorunda desteklenmiyor (%s ajanı bridge motorunda)", agent.ID)
		}
	}

	// One command, two engines - which is the point of the whole slice. The
	// user types the same thing and answers the same prompts; what differs is
	// only who owns the loop.
	var (
		runner engineRunner
		closeR = func() {}
		model  string
		// instructionFiles are the project instruction files the native loop
		// read; the bridge engine has none (its CLI reads its own).
		instructionFiles []string
		// recorder is the session's checkpoint recorder (H2.5b), nil when
		// checkpoints are off.
		recorder *checkpoint.Recorder
	)
	switch mode {
	case agents.EngineNative:
		built, err := deps.Build(req)
		if err != nil {
			return err
		}
		model = built.Model
		instructionFiles = built.InstructionFiles
		recorder = built.Checkpoint
		runner = newNativeSession(&opts, built, out, st)

	case agents.EngineBridge:
		bridge, closeBridge, err := newBridgeSession(deps, &opts, agent.ID, account, out, st)
		if err != nil {
			return err
		}
		runner, closeR = bridge, closeBridge
		recorder = bridge.checkpoint

	default:
		// The plain CLI engine is the router's job and gains nothing from this
		// command: no Amadeus tools, no approval gate, so nothing to ask.
		return fmt.Errorf(
			"%s ajanı %q motorunda - amadeus chat sadece native ve bridge motorlarını sürer",
			agent.ID, mode)
	}
	defer closeR()

	fmt.Fprintln(out, st.dim(fmt.Sprintf("%s · %s · %s · %s · %s",
		agent.Name, account.ID, mode, orDash(model), opts.workDir)))
	fmt.Fprintln(out, st.dim("oturum "+opts.sessionID))
	if line := instructionLine(instructionFiles); line != "" {
		fmt.Fprintln(out, st.dim(line))
	}

	session := &chatSession{
		opts: &opts, runner: runner, agent: agent, account: account,
		mode: mode, model: model, in: reader, out: out, style: st,
		checkpoint: recorder,
	}
	if real, err := filepath.EvalSymlinks(opts.workDir); err == nil {
		session.workRoot = real
	}

	if opts.prompt != "" {
		return session.oneShot(ctx, opts.prompt)
	}
	return session.repl(ctx)
}

// oneShot runs the -p prompt.
//
// The REPL keeps a failed turn from ending the session, which is right for a
// person at a keyboard and wrong for a script: a one-shot run that died on a
// provider error used to exit 0, so a caller could not tell it from success.
// Here a failed native turn is a non-zero exit. The error is already on the
// screen by then, so it is not printed a second time.
func (s *chatSession) oneShot(ctx context.Context, prompt string) error {
	turnID := s.beginTurn()
	err := s.runner.turn(ctx, prompt)
	if err == nil {
		s.afterTurn(turnID)
	}

	native, isNative := s.runner.(*nativeSession)
	if !isNative {
		return err
	}
	if s.opts.usageOut != "" && native.last != nil {
		report := newUsageReport(s.opts, s.agent, s.account, s.mode, s.model, native.last)
		if werr := writeUsageReport(s.opts.usageOut, report); werr != nil {
			// A telemetry file that cannot be written must not change how the
			// task itself ended.
			log.Printf("uyarı: kullanım dosyası yazılamadı: %v", werr)
		}
	}
	if err != nil {
		return err
	}
	if native.last != nil && native.last.err != nil {
		return errSilent{native.last.err}
	}
	return nil
}

// engineRunner is one conversation, whichever engine owns its loop.
type engineRunner interface {
	// turn runs one prompt to completion.
	turn(ctx context.Context, prompt string) error
	// reset drops the conversation but keeps the permissions granted so far -
	// /temizle means "start over", not "ask me everything again".
	reset()
	// state renders what the runner is carrying, for /oturum.
	state() string
	// grants lists the signatures permitted in this session.
	grants() []string
}

// buildChatDeps opens the harness's own state and assembles the engine.
//
// Every store is optional in the same additive way harness.Loop's options are:
// a store that will not open costs one capability, reported on stderr, rather
// than stopping a conversation the user asked for.
func buildChatDeps(
	ctx context.Context, opts *chatOptions, in *bufio.Reader, out io.Writer, st *style, errOut io.Writer,
) (*engine.Deps, func(), error) {
	logf := func(format string, args ...any) { fmt.Fprintf(errOut, format+"\n", args...) }
	quiet := func(string, ...any) {}

	// Bootstrap with an empty source URL resolves cache -> yaml -> empty, the
	// same precedence the gateway uses, minus the dashboard-backend it does
	// not have here. An explicitly named path skips the cache entirely.
	accountCache := cachePathFor(opts.accountsPath)
	if opts.accountsExplicit {
		accountCache = ""
	}
	agentCache := cachePathFor(opts.agentsPath)
	if opts.agentsExplicit {
		agentCache = ""
	}
	accountTable := accounts.Bootstrap(ctx, "", "", accountCache, opts.accountsPath, quiet)
	agentTable := agents.Bootstrap(ctx, "", "", agentCache, opts.agentsPath, quiet)
	if accountTable.Len() == 0 {
		return nil, nil, fmt.Errorf("hiç hesap yüklenmedi (%s) - -accounts ile yolu verin", opts.accountsPath)
	}
	// Which roster is in play is worth one line: loading the wrong one shows
	// up much later as "bilinmeyen ajan", which points at the agent rather
	// than at the file.
	logf("%d hesap, %d ajan yüklendi", accountTable.Len(), agentTable.Len())

	pendingStore, err := pending.NewStore(filepath.Join(opts.stateDir, "pending"))
	if err != nil {
		return nil, nil, fmt.Errorf("duraklatılan oturum deposu açılamadı: %w", err)
	}

	deps := &engine.Deps{
		Accounts:      accountTable,
		Agents:        agentTable,
		Pending:       pendingStore,
		Asker:         newTerminalAsker(in, out, st),
		Receipts:      receipt.NewWriter(filepath.Join(opts.stateDir, "receipts")),
		SecretsDir:    opts.secretsDir,
		ConfigBaseDir: opts.configBaseDir,
		AuditPath:     filepath.Join(opts.stateDir, "approvals.jsonl"),
		// No tool writes into the state directory (H5.1e).
		HarnessStateRoot: opts.stateDir,
		// Codex's own model list on image input (H2.9a-2), the gateway's
		// source; asked only when a turn meets an image.
		ModelCatalog: modelcatalog.New(modelcatalog.Dependencies{ConfigBaseDir: opts.configBaseDir}),
		// The compaction model setting (H3.2a): the same file name the
		// gateway keeps in its -harness-dir, read from this state dir. With
		// -state-dir pointing at the gateway's harness dir they share it.
		TaskModels: taskmodels.NewStore(filepath.Join(opts.stateDir, taskmodels.FileName)),
	}

	var closers []func()
	if !opts.noHistory {
		store, err := history.Open(filepath.Join(opts.stateDir, "history.db"))
		if err != nil {
			logf("uyarı: konuşma geçmişi açılamadı, Recall aracı devre dışı: %v", err)
		} else {
			deps.History = store
			closers = append(closers, func() { store.Close() })
		}
	}
	// The same requests.db the gateway keeps; `amadeus requests` reads it.
	// -no-history means "leave no record of this conversation", and the
	// request log holds the prompt and the system prompt in full, so the flag
	// turns it off too.
	if !opts.noHistory {
		if store, err := requestlog.Open(filepath.Join(opts.stateDir, requestLogFile)); err != nil {
			logf("uyarı: istek günlüğü açılamadı, model istekleri kaydedilmeyecek: %v", err)
		} else {
			deps.RequestLog = store
			closers = append(closers, func() { store.Close() })
		}
	}
	// Long Bash output goes to <state-dir>/spill (H2.3a), the same layout the
	// gateway keeps. -no-history means "leave no record of this
	// conversation", and a spill file is a verbatim record of what a command
	// printed, so the flag turns spill off too: Bash still keeps head + tail,
	// only the marker names no file.
	if !opts.noHistory {
		if root, err := tools.OpenSpillRoot(filepath.Join(opts.stateDir, "spill")); err != nil {
			logf("uyarı: spill dizini açılamadı, uzun komut çıktısı dosyaya yazılmayacak: %v", err)
		} else {
			deps.Spill = root
		}
	}
	// Checkpoints (H2.5b) under <state-dir>/checkpoints, the same layout the
	// gateway keeps: what Write and Edit overwrite, so /geri-al can undo a
	// turn. A pre-image is a verbatim copy of a file, so -no-history turns
	// this off too, as it does spill: /geri-al then says undo is off.
	if !opts.noHistory {
		if store, err := checkpoint.Open(filepath.Join(opts.stateDir, "checkpoints")); err != nil {
			logf("uyarı: checkpoint dizini açılamadı, dosya değişiklikleri geri alınamayacak: %v", err)
		} else {
			deps.Checkpoints = store
		}
		// Images tool results show the model (H2.9a-2), the gateway's
		// layout. A copy of what the model saw, so -no-history turns it off
		// too: an image result then reaches the model as text only.
		// The sweep keeps the images of paused turns (pending), the
		// gateway's rule.
		if store, err := mediastore.OpenWithOptions(filepath.Join(opts.stateDir, "media"),
			mediastore.Options{Protected: harness.PendingMediaDigests(pendingStore)}); err != nil {
			logf("uyarı: görsel deposu açılamadı, araçların okuduğu görseller modele verilmeyecek: %v", err)
		} else {
			deps.Media = store
		}
	}
	// Bash background jobs (H2.4) live as long as this command: every job
	// still running is killed when it returns (/çık, EOF, Ctrl-C, a hangup -
	// runChat turns SIGHUP into the context's cancellation), through
	// closeDeps, with the same short shutdown grace as the gateway
	// (tools.JobShutdownGrace). Jobs run in their own process groups, so
	// without this they would outlive the terminal.
	jobs := tools.NewJobManager()
	deps.Jobs = jobs
	closers = append(closers, jobs.Close)
	// Read-before-edit (H2.5a): what this chat session has read, so Edit and
	// Write refuse files it never read or that changed since.
	deps.Files = tools.NewFileStateManager()
	// Context measurements (H2.7a), carried across this chat's turns.
	deps.ContextUsage = harness.NewContextLedger()
	if store, err := memory.Open(filepath.Join(opts.stateDir, "memory")); err != nil {
		logf("uyarı: kalıcı bellek açılamadı, Memory aracı devre dışı: %v", err)
	} else {
		deps.Memory = store
	}
	if list, err := approval.LoadAllowlist(filepath.Join(opts.stateDir, "allowlist.json")); err != nil {
		// A corrupt allowlist is an error rather than a silent reset (Adım 3):
		// resetting would drop permissions the user granted without saying so.
		logf("uyarı: izin listesi okunamadı, 'her zaman' kararları kalıcı OLMAYACAK: %v", err)
	} else {
		deps.Allowlist = list
	}
	// Permission rules (H5.1c), next to the allowlist; a broken file is
	// reported and left out, never fatal.
	deps.Rules = approval.NewRuleSet(filepath.Join(opts.stateDir, approval.RulesFileName), func(format string, args ...any) {
		logf("uyarı: "+format, args...)
	})
	deps.Hooks = hooks.New(filepath.Join(opts.stateDir, hooks.FileName), func(format string, args ...any) {
		logf("uyarı: "+format, args...)
	})

	return deps, func() {
		for _, c := range closers {
			c()
		}
	}, nil
}

// nativeSession runs the harness's own loop - Amadeus owns the turns, the
// tools and the gate.
type nativeSession struct {
	opts     *chatOptions
	built    engine.Built
	out      io.Writer
	style    *style
	renderer *renderer

	// messages carries the conversation forward, which is what makes the REPL
	// multi-turn rather than a sequence of unrelated one-shots.
	messages []harness.Message

	// last is the most recent turn's outcome, kept for -usage-out and the
	// one-shot exit code. The REPL never reads it.
	last *turnReport
}

// turnReport is what one native turn produced, whether or not it succeeded.
type turnReport struct {
	res      harness.RunResult
	err      error
	duration time.Duration
}

func newNativeSession(opts *chatOptions, built engine.Built, out io.Writer, st *style) *nativeSession {
	return &nativeSession{opts: opts, built: built, out: out, style: st, renderer: newRenderer(out, st)}
}

func (s *nativeSession) turn(ctx context.Context, prompt string) error {
	started := time.Now()
	// The gate outlives the turn here: an environment file read approved in
	// the last turn asks again (K4).
	s.built.Gate.ForgetTurnReads()
	res, err := s.built.Loop.Run(ctx, harness.RunRequest{
		SessionID: s.opts.sessionID,
		AgentID:   s.built.Agent.ID,
		AccountID: s.built.Account.ID,
		Brand:     s.built.Account.Brand,
		WorkDir:   s.built.WorkDir,
		Prompt:    prompt,
		Messages:  s.messages,
	}, s.renderer.Event)
	s.last = &turnReport{res: res, err: err, duration: time.Since(started)}

	// Messages are kept even on failure: a run that died mid-turn is still
	// context the next attempt should have, and throwing it away would make
	// the user retype everything after one network blip.
	if len(res.Messages) > 0 {
		s.messages = res.Messages
	}
	s.renderer.Line()

	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		fmt.Fprintln(s.out, s.style.err(err.Error()))
		return nil
	}
	fmt.Fprintln(s.out, s.style.dim("· "+res.Describe()))
	return nil
}

// compactor is a runner that can compact its conversation on request; only
// the native engine is one (the bridge's CLI compacts its own).
type compactor interface {
	compact(ctx context.Context) (string, error)
}

// compact runs /sıkıştır.
func (s *chatSession) compact(ctx context.Context) {
	c, ok := s.runner.(compactor)
	if !ok {
		fmt.Fprintln(s.out, s.style.dim("elle sıkıştırma yalnız native motorda var; köprü motorunda CLI kendi bağlamını yönetir"))
		return
	}
	note, err := c.compact(ctx)
	if err != nil {
		fmt.Fprintln(s.out, s.style.err("sıkıştırma başarısız: "+err.Error()))
		return
	}
	fmt.Fprintln(s.out, s.style.dim("· "+note))
}

// compact compacts the carried conversation outside a turn (H2.7a). The
// compacted conversation replaces it only when it actually got smaller.
func (s *nativeSession) compact(ctx context.Context) (string, error) {
	res, err := s.built.Loop.Compact(ctx, harness.CompactRequest{
		SessionID: s.opts.sessionID,
		AgentID:   s.built.Agent.ID,
		AccountID: s.built.Account.ID,
		Brand:     s.built.Account.Brand,
		Messages:  s.messages,
	}, s.renderer.Event)
	s.renderer.Line()
	if err != nil {
		return "", err
	}
	if res.Compacted {
		s.messages = res.Messages
	}
	return res.Note, nil
}

func (s *nativeSession) reset()           { s.messages = nil }
func (s *nativeSession) grants() []string { return s.built.Gate.SessionGrants() }
func (s *nativeSession) state() string {
	out := fmt.Sprintf("mesaj   %d", len(s.messages))
	if line := instructionLine(s.built.InstructionFiles); line != "" {
		out += "\n" + line
	}
	return out
}

// instructionLine renders "talimat: AGENTS.md (+CLAUDE.md, ...)", or "" when
// no project instruction file was read.
func instructionLine(files []string) string {
	if len(files) == 0 {
		return ""
	}
	line := "talimat: " + files[0]
	if len(files) > 1 {
		line += " (+" + strings.Join(files[1:], ", ") + ")"
	}
	return line
}

// chatSession is the REPL shell around whichever engine is running.
type chatSession struct {
	opts    *chatOptions
	runner  engineRunner
	agent   agents.Agent
	account accounts.Account
	mode    agents.EngineMode
	model   string
	in      *bufio.Reader
	out     io.Writer
	style   *style
	// checkpoint is the session's checkpoint recorder (H2.5b), nil when off;
	// workRoot is the workdir resolved, for showing recorded paths.
	checkpoint *checkpoint.Recorder
	workRoot   string
}

// repl reads prompts until the user leaves or stdin ends.
func (s *chatSession) repl(ctx context.Context) error {
	fmt.Fprintln(s.out, s.style.dim("/yardım komutları listeler, /çık kapatır"))

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprint(s.out, s.style.bold("\n› "))

		line, err := readPromptLine(ctx, s.in)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && strings.TrimSpace(line) == "" {
			// EOF closes the session normally: `echo "..." | amadeus chat` is
			// a legitimate way to run one prompt.
			fmt.Fprintln(s.out)
			return nil
		}
		prompt := strings.TrimSpace(line)
		if prompt == "" {
			continue
		}
		if handled, quit := s.command(ctx, prompt); handled {
			if quit {
				return nil
			}
			continue
		}
		turnID := s.beginTurn()
		if err := s.runner.turn(ctx, prompt); err != nil {
			return err
		}
		s.afterTurn(turnID)
	}
}

// readPromptLine reads the next prompt line, giving up when ctx ends first.
// Without this, a run cancelled while idle at the prompt (Ctrl-C, SIGTERM, a
// hangup whose terminal read does not fail) sat in ReadString until someone
// pressed Enter, and its closers - background jobs among them - waited with
// it. The read goroutine is abandoned on cancellation, like
// terminalAsker.readLine's: cancellation here means the process is leaving.
func readPromptLine(ctx context.Context, in *bufio.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := in.ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case r := <-ch:
		return r.line, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// command handles the slash commands. Returns whether the line was a command,
// and whether it ends the session.
func (s *chatSession) command(ctx context.Context, line string) (handled, quit bool) {
	if !strings.HasPrefix(line, "/") {
		return false, false
	}
	switch strings.ToLower(strings.Fields(line)[0]) {
	case "/çık", "/cik", "/quit", "/exit":
		return true, true

	case "/yardım", "/yardim", "/help":
		fmt.Fprintln(s.out, s.style.dim(strings.Join([]string{
			"/yardım      bu liste",
			"/izinler     bu oturumda verilen izinler",
			"/oturum      oturum kimliği, ajan, hesap, workdir",
			"/temizle     konuşmayı sıfırla (izinler korunur)",
			"/geri-al     son turun Write/Edit dosya değişikliklerini geri al (Bash'inkiler hariç; çakışmada: /geri-al zorla)",
			"/sıkıştır    konuşmayı sıkıştır: eski araç sonuçlarını buda, eski kısmı özetle (yalnız native motor)",
			"/çık         çık",
		}, "\n")))
		return true, false

	case "/izinler":
		grants := s.runner.grants()
		if len(grants) == 0 {
			fmt.Fprintln(s.out, s.style.dim("bu oturumda henüz izin verilmedi"))
			return true, false
		}
		for _, g := range grants {
			fmt.Fprintln(s.out, s.style.dim("  "+g))
		}
		return true, false

	case "/oturum":
		fmt.Fprintln(s.out, s.style.dim(fmt.Sprintf(
			"oturum %s\najan    %s (%s)\nhesap   %s\nmotor   %s\nmodel   %s\nworkdir %s\n%s",
			s.opts.sessionID, s.agent.ID, s.agent.Name, s.account.ID,
			s.mode, orDash(s.model), s.opts.workDir, s.runner.state())))
		return true, false

	case "/temizle":
		s.runner.reset()
		fmt.Fprintln(s.out, s.style.dim("konuşma sıfırlandı"))
		return true, false

	case "/geri-al":
		s.undo(strings.Fields(line)[1:])
		return true, false

	case "/sıkıştır", "/sikistir", "/compact":
		s.compact(ctx)
		return true, false

	default:
		fmt.Fprintln(s.out, s.style.dim("bilinmeyen komut - /yardım"))
		return true, false
	}
}

// cachePathFor names the crash-safe cache beside a roster file, matching the
// gateway's own accounts.cache.yaml / agents.cache.yaml convention.
func cachePathFor(path string) string {
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + ".cache" + ext
}

func newSessionID() string {
	return fmt.Sprintf("cli-%d", time.Now().UnixNano())
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func init() {
	// The harness logs degraded capabilities through the standard logger
	// (unreadable memory, a history line that could not be written). On a
	// terminal those belong on stderr without a timestamp prefix competing
	// with the conversation.
	log.SetFlags(0)
	log.SetPrefix("amadeus: ")
}
