package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/worktree"
)

// Worker worktrees (H6.2a): InviteAgent(isolation:"worktree") gives the invited
// agent its own git worktree and branch. The inviting agent merges the branch;
// the gateway never writes to the main branch or to the inviting agent's tree.

// IsolationWorktree is the one value of InviteAgent's isolation parameter.
const IsolationWorktree = "worktree"

const (
	// maxRoomWorktrees bounds the worktrees one room can hold.
	maxRoomWorktrees = 4
	// maxDirtyListed bounds the file names a dirty-tree warning lists.
	maxDirtyListed = 20
	// maxCommitErrorBytes bounds the commit error WaitAgent shows.
	maxCommitErrorBytes = 240
	// finalizeTimeout bounds one FinalizeWorkspace (it runs on a context that
	// the turn's own cancellation does not reach).
	finalizeTimeout = 2 * time.Minute
)

var (
	// workspacePendingWait is how long WaitAgent waits for a worker that holds a
	// final result but still has a turn running before it answers "pending".
	workspacePendingWait = 10 * time.Second
	workspacePollEvery   = 100 * time.Millisecond
)

// WorkerWorktrees switches the isolation parameter on. A nil value is the
// feature off: no schema, description or behavior differs from before.
type WorkerWorktrees struct {
	// BaseDir is the gateway's worktree base directory; worker worktrees live
	// under BaseDir/workers unless WorkersDir says otherwise.
	BaseDir string
	// WorkersDir is where worker worktrees are made when set
	// (-worker-worktree-dir / AMADEUS_WORKER_WORKTREE_DIR). Either way it must
	// lie outside the repository the worktree is made from.
	WorkersDir string
	// ValidateDir resolves and approves a worker's directory the way every
	// working directory is checked (symlinks, allowed roots). Required.
	ValidateDir func(dir string) (string, error)
}

// workersDir is the directory worker worktrees are made in.
func (c *WorkerWorktrees) workersDir() string {
	if c.WorkersDir != "" {
		return c.WorkersDir
	}
	return filepath.Join(c.BaseDir, "workers")
}

// workersDirSetting names the setting that moves the worktrees, for the refusal
// that asks the person to change it.
func (c *WorkerWorktrees) workersDirSetting() string {
	if c.WorkersDir != "" {
		return "-worker-worktree-dir (AMADEUS_WORKER_WORKTREE_DIR)"
	}
	return "-worktree-base-dir ya da -worker-worktree-dir (AMADEUS_WORKER_WORKTREE_DIR)"
}

// realPathOf resolves symlinks in the part of p that exists and keeps the rest
// as written, so a directory that is not made yet still gets its real place.
func realPathOf(p string) (string, error) {
	p = filepath.Clean(p)
	var rest []string
	for cur := p; ; cur = filepath.Dir(cur) {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, rest[i])
			}
			return resolved, nil
		}
		if filepath.Dir(cur) == cur {
			return "", fmt.Errorf("cannot resolve %s", p)
		}
		rest = append(rest, filepath.Base(cur))
	}
}

// workerWorktreeSentence is appended to the WaitAgent and ListAgents
// descriptions while the feature is on.
const workerWorktreeSentence = " An agent invited with isolation \"worktree\" has its work on the branch named in its workspace; merging it is your job (git merge <branch>), the gateway never merges."

// isolationParamDescription is the isolation property of InviteAgent's schema.
const isolationParamDescription = `Optional. "worktree" gives the invited agent its own git worktree and branch (a fresh checkout of your current HEAD outside the repository: no node_modules, .env or build output, except the ignored files the repository's .worktreeinclude lists, never secrets; your uncommitted changes are not in it). The agent works only there; when it finishes the gateway commits its changes to that branch, and you merge the branch yourself (git merge <branch>). Needs your directory to be inside a git repository with a commit; at most 4 worktrees per room. Omit it and the agent shares your directory.`

// workerSafeName turns an agent id (which may hold ':' or '/') into a name that
// is safe as a directory and a branch component. The hash keeps two ids that
// sanitize alike (a/b, a-b) apart.
func workerSafeName(id string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	base := strings.Trim(b.String(), "-_")
	if len(base) > 32 {
		base = strings.Trim(base[:32], "-_")
	}
	if base == "" {
		base = "agent"
	}
	sum := sha256.Sum256([]byte(id))
	return base + "-" + hex.EncodeToString(sum[:3])
}

// roomShortID is the part of a room id worktree names carry.
func roomShortID(roomID string) string {
	short := workerSafeShort(strings.TrimPrefix(roomID, "rm-"))
	if len(short) > 8 {
		short = short[:8]
	}
	if short == "" {
		short = "room"
	}
	return short
}

func workerSafeShort(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// workspacePlan is what InviteAgent decided about an isolated invite before it
// wrote anything.
type workspacePlan struct {
	existing *room.Workspace
	// new worktree (existing is nil)
	repoRoot, dir, branch, baseSHA, workDir string
	// base is the real workers directory dir lies in; commonDir is the
	// repository's git directory.
	base, commonDir string
	dirtyNames      []string
	dirtyTotal      int
	// included is what .worktreeinclude brought into the new worktree.
	included worktree.IncludeReport
}

// planWorkspace checks everything an isolated invite needs and writes nothing:
// the room, the repository, its HEAD, where the worktree would go. The room's
// worktree limit is taken at the reservation (ReserveWorkspace), not here.
func (t *inviteAgentTool) planWorkspace(ctx context.Context, roomID string, roomExists bool, targetID string) (*workspacePlan, Result, bool) {
	if roomExists {
		rm, err := t.store.Get(ctx, roomID)
		if err != nil {
			return nil, Fail(ClassInvalidInput, "oda okunamadı: %v", err), false
		}
		if rm.Kind != room.KindSubagent {
			return nil, Fail(ClassInvalidInput, "isolation yalnız alt ajan odalarında kullanılır, grup odalarında değil"), false
		}
		existing, found, err := t.store.WorkspaceFor(ctx, roomID, targetID)
		if err != nil {
			return nil, Fail(ClassInvalidInput, "worktree kaydı okunamadı: %v", err), false
		}
		if found && existing.State != room.WorkspaceRemoved {
			if err := verifyWorkspace(existing); err != nil {
				return nil, Fail(ClassInvalidInput, "%s için ayrılmış worktree kullanılamıyor: %v; kendiliğinden üst dizine düşülmez", targetID, err), false
			}
			return &workspacePlan{existing: &existing}, Result{}, true
		}
	}
	repoRoot, rel, err := worktree.RepoRoot(t.workDir)
	if err != nil {
		return nil, Fail(ClassInvalidInput, "isolation \"worktree\" için çalışma dizinin bir git deposunda olmalı (%s bir git deposu değil); isolation vermeden davet edersen işçi dizinini paylaşır", t.workDir), false
	}
	baseSHA, err := worktree.HeadSHA(t.workDir)
	if err != nil {
		return nil, Fail(ClassInvalidInput, "isolation \"worktree\" için depoda en az bir commit (HEAD) olmalı"), false
	}
	// Asked of git in the repository itself: its .git is a file when the
	// directory is a linked worktree.
	commonDir, err := worktree.CommonDir(repoRoot)
	if err != nil {
		return nil, Fail(ClassInvalidInput, "deponun git dizini okunamadı: %v", err), false
	}
	// The worktrees live outside the repository: with a base inside it they
	// would sit in the very tree the inviting agent works in.
	base, err := realPathOf(t.worktrees.workersDir())
	if err != nil {
		return nil, Fail(ClassInvalidInput, "işçi worktree tabanı çözülemedi (%s): %v; %s ayarını değiştir", t.worktrees.workersDir(), err, t.worktrees.workersDirSetting()), false
	}
	if base == repoRoot || worktree.IsUnder(repoRoot, base) {
		return nil, Fail(ClassInvalidInput, "işçi worktree tabanı (%s) üst deponun (%s) içinde; depo dışında bir dizin için %s ayarını değiştir", base, repoRoot, t.worktrees.workersDirSetting()), false
	}
	names, total, err := worktree.DirtyFiles(t.workDir, maxDirtyListed)
	if err != nil {
		return nil, Fail(ClassInvalidInput, "çalışma ağacı durumu okunamadı: %v", err), false
	}
	name := roomShortID(roomID) + "-" + workerSafeName(targetID)
	dir := filepath.Join(base, name)
	if _, err := os.Lstat(dir); err == nil {
		return nil, Fail(ClassInvalidInput, "worktree dizini zaten var: %s", dir), false
	}
	workDir := dir
	if rel != "." {
		workDir = filepath.Join(dir, rel)
	}
	return &workspacePlan{
		repoRoot: repoRoot, dir: dir, branch: "amadeus/" + name, baseSHA: baseSHA, workDir: workDir, base: base, commonDir: commonDir,
		dirtyNames: names, dirtyTotal: total,
	}, Result{}, true
}

// reservation is the record a seat is taken with (state creating).
func (p *workspacePlan) reservation(roomID, agentID string) room.Workspace {
	return room.Workspace{
		RoomID: roomID, AgentID: agentID, Path: p.workDir, RepoDir: p.repoRoot, Branch: p.branch, BaseSHA: p.baseSHA,
		WorktreeRoot: p.dir, CommonDir: p.commonDir,
	}
}

// brokenWorkspaceFail is the refusal for a worker whose earlier worktree could
// not be taken back.
func brokenWorkspaceFail(w room.Workspace) Result {
	return Fail(ClassInvalidInput, "%s için yarım kalmış bir worktree var, önce temizlenmeli: %s (%s)", w.AgentID, w.WorktreeRoot, w.CommitError)
}

// create makes the worktree of a new plan and approves its directory. On a
// failure what this call made is taken back through git; when that fails too the
// error wraps worktree.ErrRollbackFailed (the seat must then be kept, see
// abandonWorktree). The returned workspace holds the real path, the worktree's
// root and the git directory as git reports them.
func (p *workspacePlan) create(cfg *WorkerWorktrees) (room.Workspace, error) {
	if err := worktree.CreateIsolated(p.repoRoot, p.dir, p.branch, p.baseSHA, p.base); err != nil {
		return room.Workspace{}, fmt.Errorf("worktree oluşturulamadı: %w", err)
	}
	refuse := func(format string, args ...any) (room.Workspace, error) {
		err := fmt.Errorf(format, args...)
		if rbErr := p.rollback(); rbErr != nil {
			err = fmt.Errorf("%w; %w: %v", err, worktree.ErrRollbackFailed, rbErr)
		}
		return room.Workspace{}, err
	}
	resolved, err := cfg.ValidateDir(p.workDir)
	if err != nil {
		return refuse("worktree dizini kabul edilmedi (%s): %v", p.workDir, err)
	}
	real, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		return refuse("worktree dizini çözülemedi (%s): %v", resolved, err)
	}
	if !worktree.IsUnder(p.base, real) {
		return refuse("worktree yolu (%s) işçi tabanının (%s) altında değil", real, p.base)
	}
	root, common, err := worktree.Identity(real, p.repoRoot)
	if err != nil {
		return refuse("worktree kimliği okunamadı (%s): %v", real, err)
	}
	if root != p.dir || common != p.commonDir {
		return refuse("worktree kökü (%s) ya da git dizini (%s) beklenenden farklı (%s, %s)", root, common, p.dir, p.commonDir)
	}
	return room.Workspace{Path: real, RepoDir: p.repoRoot, Branch: p.branch, BaseSHA: p.baseSHA, WorktreeRoot: root, CommonDir: common}, nil
}

// rollback takes back the worktree and branch this plan's call made.
func (p *workspacePlan) rollback() error {
	return worktree.RemoveCreated(p.repoRoot, p.dir, p.branch, p.baseSHA, p.base)
}

// abandonWorktree gives the reserved seat back after an invite failed once the
// worktree (when madeWorktree) was made. The worktree is taken away first; if
// that cannot be done the seat is not released: it becomes a broken one that names
// the leftover, so nothing is left on disk unrecorded. It returns what could not
// be undone.
func (t *inviteAgentTool) abandonWorktree(ctx context.Context, plan *workspacePlan, roomID, agentID string, madeWorktree bool) error {
	ctx = context.WithoutCancel(ctx)
	if madeWorktree {
		if err := plan.rollback(); err != nil {
			return errors.Join(err, breakSeat(ctx, t.store, roomID, agentID, err))
		}
	}
	return t.store.ReleaseWorkspace(ctx, roomID, agentID)
}

// breakSeat keeps the seat of a worktree that could not be taken back as a
// broken record carrying why.
func breakSeat(ctx context.Context, store *room.Store, roomID, agentID string, cause error) error {
	return store.BreakWorkspace(context.WithoutCancel(ctx), roomID, agentID, shortError(cause))
}

// brokenInviteFail answers an invite whose worktree could not be undone, with
// the leftover named.
func brokenInviteFail(ctx context.Context, store *room.Store, roomID, agentID, dir string, cause error) Result {
	msg := fmt.Sprintf("worktree temizlenemedi, önce temizlenmeli: %s (%s)", dir, shortError(cause))
	if err := breakSeat(ctx, store, roomID, agentID, cause); err != nil {
		msg += fmt.Sprintf("; kayıt işaretlenemedi: %v", err)
	}
	return Fail(ClassInvalidInput, "%s", msg)
}

// dirtyWarning is the warning an isolated invite carries when the inviting
// agent's tree has changes the worker cannot see.
func (p *workspacePlan) dirtyWarning() string {
	if p.dirtyTotal == 0 {
		return ""
	}
	list := strings.Join(p.dirtyNames, ", ")
	if p.dirtyTotal > len(p.dirtyNames) {
		list += fmt.Sprintf(", … (+%d)", p.dirtyTotal-len(p.dirtyNames))
	}
	return fmt.Sprintf("çalışma ağacında commit edilmemiş %d değişiklik var (%s); işçi bunları GÖRMEZ, yalnız HEAD'in taze checkout'unu görür", p.dirtyTotal, list)
}

// includeWarning says what .worktreeinclude asked for and the worktree lacks.
func (p *workspacePlan) includeWarning() string {
	var parts []string
	if r := p.included; r.SecretsTotal > 0 {
		parts = append(parts, fmt.Sprintf("%s: gizli dosyalar kopyalanmadı (%s)", worktree.IncludeFile, listedOf(r.Secrets, r.SecretsTotal)))
	}
	if r := p.included; len(r.Failed) > 0 {
		parts = append(parts, fmt.Sprintf("%s: kopyalanamayan var (%s)", worktree.IncludeFile, strings.Join(r.Failed, "; ")))
	}
	return strings.Join(parts, ". ")
}

func listedOf(names []string, total int) string {
	list := strings.Join(names, ", ")
	if total > len(names) {
		list += fmt.Sprintf(", … (+%d)", total-len(names))
	}
	return list
}

// secretForWorker reports a file no list may bring into a worker's copy: the
// secret rows of the protected path table, a project's own .env included.
func secretForWorker(rel string) bool { return SecretPath(rel, true) }

// isolationNote is what an isolated worker's task prompt says about where it is
// and, for a worktree made by this invite (fresh), what is ready in it.
func isolationNote(w room.Workspace, included worktree.IncludeReport, fresh bool) string {
	ready := "node_modules, .env ve derleme çıktısı yok"
	if included.CopiedTotal > 0 {
		ready = fmt.Sprintf("yok sayılan dosyalardan yalnız şunlar hazır geldi: %s; .env ve başka derleme çıktısı yok", listedOf(included.Copied, included.CopiedTotal))
	}
	ready = "Taze checkout: " + ready
	if !fresh {
		ready = "Kopya önceki işinden kaldığı gibi"
	}
	return fmt.Sprintf("\n\n(Ayrı bir kopyadasın: %s dizinindeki git worktree'si, dalın %s. %s. "+
		"Yalnız bu dizinde çalış, ana dala birleştirme YAPMA; iş bitince gateway değişikliklerini bu dala kaydeder.)", w.Path, w.Branch, ready)
}

// workDirForAgent is where a turn for agentID in roomID runs: its worktree if it
// has one (reactivating a finished one, since a turn is about to start), the
// fallback otherwise. A worktree whose directory is gone is an error, never the
// fallback.
func workDirForAgent(ctx context.Context, store *room.Store, roomID, agentID, fallback string) (string, error) {
	w, found, err := store.WorkspaceFor(ctx, roomID, agentID)
	if err != nil {
		return "", err
	}
	if !found {
		return fallback, nil
	}
	return workspaceDir(ctx, store, w)
}

// WorkDirForSession is workDirForAgent for the gateway paths that hold only a
// session id (the dispatcher, the turn endpoints, the queued turn, a resumed
// approval): the one answer to "where does this session's turn run".
func WorkDirForSession(ctx context.Context, store *room.Store, sessionID, fallback string) (string, error) {
	if store == nil {
		return fallback, nil
	}
	w, found, err := store.WorkspaceForSession(ctx, sessionID)
	if err != nil {
		return "", err
	}
	if !found {
		return fallback, nil
	}
	return workspaceDir(ctx, store, w)
}

// errRemovedWorkspace is what every path that would run a turn for a worker whose
// worktree was cleaned up says. The worker is never sent to another directory.
var errRemovedWorkspace = errors.New(`işçinin ayrı kopyası temizlendi (iş birleştirilmişti); yeniden çalıştırmak için isolation: "worktree" ile yeniden davet et`)

// verifyWorkspace is the check every use of a worker's directory goes through:
// the recorded real path is still the worker's own linked worktree of the
// recorded repository (no symlink swapped in, not the main checkout, git names
// the recorded root as its top level and the recorded git directory as its own).
func verifyWorkspace(w room.Workspace) error {
	switch w.State {
	case room.WorkspaceCreating:
		return errors.New("worktree henüz hazırlanıyor ya da yarım kaldı")
	case room.WorkspaceBroken:
		return fmt.Errorf("worktree önce temizlenmeli: %s (%s)", w.WorktreeRoot, w.CommitError)
	case room.WorkspaceRemoved:
		return errRemovedWorkspace
	}
	return worktree.VerifyLinked(worktree.Recorded{Path: w.Path, Root: w.WorktreeRoot, RepoDir: w.RepoDir, CommonDir: w.CommonDir})
}

// workspaceDir verifies a worker's worktree and brings a finished one back to
// active, which takes a seat of the room's four like a new worktree: with four
// live ones the turn is refused, not opened.
func workspaceDir(ctx context.Context, store *room.Store, w room.Workspace) (string, error) {
	if err := verifyWorkspace(w); err != nil {
		return "", fmt.Errorf("%s için ayrılmış worktree kullanılamıyor (%s): %v", w.AgentID, w.Path, err)
	}
	if w.State != room.WorkspaceActive {
		// Only a look: the seat is taken when the turn starts (BeginWorkerTurn),
		// so a dispatch that fails before that holds none. The look gives the
		// inviter the refusal at once instead of a turn that fails later.
		all, err := store.WorkspacesFor(ctx, w.RoomID)
		if err != nil {
			return "", err
		}
		live := 0
		for _, o := range all {
			if o.AgentID != w.AgentID && (o.State == room.WorkspaceActive || o.State == room.WorkspaceCreating) {
				live++
			}
		}
		if live >= maxRoomWorktrees {
			return "", seatError(w.AgentID, room.ErrWorkspaceLimit)
		}
	}
	return w.Path, nil
}

// seatError words a refused reactivation of a finished worktree.
func seatError(agentID string, err error) error {
	if errors.Is(err, room.ErrWorkspaceLimit) {
		return fmt.Errorf("%s için bitmiş worktree yeniden etkinleştirilemiyor: bu odada zaten %d etkin worktree var (en çok %d); önce başka bir işçi bitmeli ya da kapatılmalı",
			agentID, maxRoomWorktrees, maxRoomWorktrees)
	}
	return err
}

// beforeWorkspaceCommit is a seam for tests: it runs inside the gate, just
// before a commit.
var beforeWorkspaceCommit func()

// FinalizeWorkspace records what a worker did: it commits the worktree's changes
// to the worker's branch (no commit when there are none, no hook run) and notes
// the branch's head and the commit error on the record. It is called at the end
// of every worker turn (every path that opens one) and when StopSession has
// stopped the worker. It takes the worker's gate: while a turn runs it does
// nothing (that turn's own end commits), and a turn that starts during the commit
// waits for it. It is idempotent; an agent without a worktree is a no-op. It runs
// on a context the caller's cancellation does not reach, so an interrupted turn's
// partial work is recorded too. A failed commit is returned, noted on the record,
// and the worktree is marked finished all the same: the result is delivered
// either way. Nothing is committed when the directory is not the worker's own
// worktree any more, or when its HEAD has left the recorded branch.
func FinalizeWorkspace(ctx context.Context, store *room.Store, roomID, agentID string) error {
	if _, found, err := store.WorkspaceFor(context.WithoutCancel(ctx), roomID, agentID); err != nil || !found {
		return err
	}
	g := gateOf(roomID, agentID)
	if !g.startCommit() {
		return nil
	}
	defer g.finishCommit()
	return commitWorkspace(ctx, store, roomID, agentID)
}

// commitWorkspace is the commit itself; the caller holds the worker's gate.
func commitWorkspace(ctx context.Context, store *room.Store, roomID, agentID string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()
	// Read under the gate: what the record says now is what is committed.
	w, found, err := store.WorkspaceFor(ctx, roomID, agentID)
	if err != nil || !found {
		return err
	}
	if w.State == room.WorkspaceRemoved {
		return nil // nothing left to commit in
	}
	if err := verifyWorkspace(w); err != nil {
		return fmt.Errorf("worktree doğrulanamadı, commit yapılmadı: %w", err)
	}
	if beforeWorkspaceCommit != nil {
		beforeWorkspaceCommit()
	}
	var commitErr error
	if branch, berr := worktree.CurrentBranch(w.Path); berr != nil {
		commitErr = fmt.Errorf("worktree HEAD'i okunamadı, commit yapılmadı: %w", berr)
	} else if branch != w.Branch {
		where := "detached HEAD"
		if branch != "" {
			where = "dal " + branch
		}
		commitErr = fmt.Errorf("worktree HEAD'i kayıtlı dalda değil (%s; kayıtlı %s), commit yapılmadı", where, w.Branch)
	} else {
		_, commitErr = worktree.CommitAll(w.Path, fmt.Sprintf("chore(amadeus): worker changes (room %s, agent %s)", roomID, agentID))
	}
	head := ""
	if sha, err := worktree.BranchTip(w.Path, w.Branch); err == nil {
		head = sha
	}
	note := ""
	if commitErr != nil {
		note = shortError(commitErr)
	}
	if err := store.FinishWorkspace(ctx, roomID, agentID, head, note); err != nil {
		return errors.Join(commitErr, err)
	}
	return commitErr
}

// workspaceView is the workspace object WaitAgent and ListAgents show. It never
// carries a diff.
type workspaceView struct {
	Branch       string `json:"branch"`
	BaseSHA      string `json:"base_sha"`
	HeadSHA      string `json:"head_sha"`
	CommitsAhead int    `json:"commits_ahead"`
	FilesChanged int    `json:"files_changed"`
	Path         string `json:"path"`
	CommitError  string `json:"commit_error,omitempty"`
	// Removed: the worktree and branch were cleaned up (the work was merged).
	Removed bool `json:"removed,omitempty"`
	// Pending: the worker has a turn running, so its changes are not recorded
	// yet; head_sha and the counts are not given.
	Pending bool `json:"pending,omitempty"`
}

// workspaceReport is the workspace of one worker as WaitAgent and ListAgents
// show it. It only reads: a report never commits and never changes the record.
// busy says whether the worker has a turn running or queued now (nil: no); the
// worker's gate says the same for a turn the gateway is running. A running
// worker is pending: with waitForIdle (a final result, WaitAgent) the call first
// waits up to workspacePendingWait for the turn to end. Otherwise the branch is
// shown as the turn ends have recorded it. A nil view means the agent has no
// worktree.
func workspaceReport(ctx context.Context, store *room.Store, roomID, agentID string, busy func(context.Context) bool, waitForIdle bool) (*workspaceView, error) {
	w, found, err := store.WorkspaceFor(ctx, roomID, agentID)
	if err != nil || !found {
		return nil, err
	}
	view := &workspaceView{Branch: w.Branch, BaseSHA: w.BaseSHA, HeadSHA: w.HeadSHA, Path: w.Path}
	if w.State == room.WorkspaceRemoved {
		view.Removed = true
		return view, nil
	}
	if w.State == room.WorkspaceCreating || w.State == room.WorkspaceBroken {
		view.CommitError = shortError(verifyWorkspace(w))
		return view, nil
	}
	running := func() bool { return (busy != nil && busy(ctx)) || workerTurnActive(roomID, agentID) }
	if waitForIdle && running() {
		deadline := time.Now().Add(workspacePendingWait)
		for running() && time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(workspacePollEvery)
		}
	}
	if running() {
		view.HeadSHA, view.Pending = "", true
		return view, nil
	}
	// The record may have moved while the call waited (the turn's end commits).
	if w, found, err = store.WorkspaceFor(ctx, roomID, agentID); err != nil || !found {
		return nil, err
	}
	view.Branch, view.BaseSHA, view.HeadSHA, view.Path = w.Branch, w.BaseSHA, w.HeadSHA, w.Path
	return fillWorkspaceStats(view, w), nil
}

// fillWorkspaceStats reads the branch's state from git into view. A worktree
// that fails the check (or that git cannot be read in) is shown from the record
// with the reason in commit_error; the last commit error on the record is shown
// as it is.
func fillWorkspaceStats(view *workspaceView, w room.Workspace) *workspaceView {
	if err := verifyWorkspace(w); err != nil {
		view.CommitError = shortError(err)
		return view
	}
	view.CommitError = w.CommitError
	stats, err := worktree.Stats(w.Path, w.BaseSHA, "refs/heads/"+w.Branch)
	if err != nil {
		if view.CommitError == "" {
			view.CommitError = shortError(err)
		}
		return view
	}
	view.HeadSHA, view.CommitsAhead, view.FilesChanged = stats.HeadSHA, stats.CommitsAhead, stats.FilesChanged
	return view
}

// absPathPattern finds an absolute path in an error text (after a space, quote,
// bracket, colon or equals sign); shortError masks it so a record or a tool
// result does not carry the user's directory layout.
var absPathPattern = regexp.MustCompile(`(^|[\s'"(:=])/[^\s'"():]+`)

// shortError is err as one short line, absolute paths masked as <worktree>.
func shortError(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	text = absPathPattern.ReplaceAllString(text, "${1}<worktree>")
	if len(text) > maxCommitErrorBytes {
		text = cutUTF8(text, maxCommitErrorBytes) + "…"
	}
	return text
}

// RecoverWorkspaces settles, at gateway start, the seats an earlier run left:
// a creating seat is a worktree that was being made when the gateway stopped (it
// may exist, half or whole, or not at all; the branch may exist). Each is taken
// back through git the way a failed invite is (only what the record names, under
// the workers directory, never by a repository-wide prune) and its seat is
// dropped; what cannot be taken back (or lies outside the workers directory
// now) becomes a broken seat with the reason. A broken seat is tried again the
// same way. It returns the problems it could not settle, for the log.
func RecoverWorkspaces(ctx context.Context, store *room.Store, cfg *WorkerWorktrees, gates *StartupGates) error {
	if store == nil || cfg == nil {
		return nil
	}
	seats, err := store.UnsettledWorkspaces(ctx)
	if err != nil || len(seats) == 0 {
		return err
	}
	base, err := realPathOf(cfg.workersDir())
	if err != nil {
		return fmt.Errorf("işçi worktree tabanı çözülemedi: %w", err)
	}
	var problems []error
	for _, w := range seats {
		func() {
			defer gates.Release(w.RoomID, w.AgentID) // the seat is settled: its turns may go on
			rbErr := worktree.RemoveCreated(w.RepoDir, w.WorktreeRoot, w.Branch, w.BaseSHA, base)
			if rbErr == nil {
				if err := store.DropUnsettledWorkspace(ctx, w.RoomID, w.AgentID); err != nil {
					problems = append(problems, err)
				}
				return
			}
			problems = append(problems, fmt.Errorf("%s/%s: %w", w.RoomID, w.AgentID, rbErr))
			if w.State == room.WorkspaceCreating {
				if err := store.BreakWorkspace(ctx, w.RoomID, w.AgentID, shortError(rbErr)); err != nil {
					problems = append(problems, err)
				}
			}
		}()
	}
	return errors.Join(problems...)
}
