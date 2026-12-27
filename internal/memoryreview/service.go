package memoryreview

import (
	"context"
	"errors"
	"log"
	"sort"
	"sync"
	"time"
)

// Clock is the time the service reads and sets timers on; tests inject one.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a stoppable timer.
type Timer interface{ Stop() bool }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) Timer {
	return time.AfterFunc(d, f)
}

// Config builds a Service.
type Config struct {
	// Dir is the review directory (<harness dir>/memory-review). Created
	// private on the first write.
	Dir     string
	Backend Backend
	Memory  Memory
	// Clock defaults to the real one; Logf to log.Printf.
	Clock Clock
	Logf  func(string, ...any)
}

// Last is how the newest review ended.
type Last struct {
	At      time.Time `json:"at"`
	Result  Result    `json:"result"`
	Applied int       `json:"applied"`
}

// chatState is one chat's line in state.json: counters and ids, no text.
type chatState struct {
	Job
	Count       int       `json:"count"`
	PersonTurns []string  `json:"person_turns,omitempty"`
	LastTurnAt  time.Time `json:"last_turn_at"`
	NextTryAt   time.Time `json:"next_try_at,omitempty"`
	Failures    int       `json:"failures,omitempty"`
}

type stateBody struct {
	Chats map[string]*chatState `json:"chats"`
	// Runs are the starts of the last 24 hours' reviews (the daily cap).
	Runs []time.Time `json:"runs,omitempty"`
	Last *Last       `json:"last,omitempty"`
}

// timerSlot is a chat's pending timer; gen tells a stale firing from the
// current one.
type timerSlot struct {
	timer Timer
	gen   uint64
}

// Service is the review's scheduler and its public face.
type Service struct {
	dir     string
	clock   Clock
	logf    func(string, ...any)
	store   Memory
	changes *Changes
	tasks   *taskList
	rv      *reviewer

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	kick   chan struct{}

	mu      sync.Mutex
	enabled bool
	closed  bool
	loaded  bool
	state   stateBody
	running map[string]int
	timers  map[string]*timerSlot
	gen     uint64
	busy    bool
	stopRun context.CancelFunc

	// persistMu orders the writes of state.json.
	persistMu sync.Mutex
}

// New builds the service and reads the person's switch (setting.json) and
// nothing else: the state is read by Start, only when the switch is on.
func New(cfg Config) *Service {
	clock := cfg.Clock
	if clock == nil {
		clock = realClock{}
	}
	logf := cfg.Logf
	if logf == nil {
		logf = log.Printf
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{dir: cfg.Dir, clock: clock, logf: logf, store: cfg.Memory,
		changes: newChanges(cfg.Dir, clock.Now), tasks: &taskList{dir: cfg.Dir, now: clock.Now}, ctx: ctx, cancel: cancel,
		kick: make(chan struct{}, 1), running: map[string]int{}, timers: map[string]*timerSlot{}}
	s.rv = &reviewer{backend: cfg.Backend, store: cfg.Memory, changes: s.changes, tasks: s.tasks, enabled: s.Enabled, logf: logf, room: s.mergeRoom}
	enabled, err := LoadSetting(cfg.Dir)
	if err != nil {
		logf("memoryreview: ayar dosyası okunamadı, özellik KAPALI sayıldı: %v", classOf(err))
	}
	s.enabled = enabled
	return s
}

// Enabled reports the switch in force.
func (s *Service) Enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled && !s.closed
}

// Start settles what a crash left, reads the state and sets the timers of the
// chats already over the threshold (they are tried after the usual silence),
// when the switch is on; it starts the state writer.
func (s *Service) Start() {
	s.wg.Add(1)
	go s.persistLoop()
	s.mu.Lock()
	enabled := s.enabled
	s.mu.Unlock()
	if enabled {
		s.activate()
	}
}

// activate reads the state (once), settles pending records and arms the
// timers. Called with the switch on, not under mu.
func (s *Service) activate() {
	if err := s.changes.reconcile(s.store); err != nil {
		s.logf("memoryreview: bekleyen kayıtlar yoklanamadı: %v", classOf(err))
	}
	var body stateBody
	_, err := readJSON(s.dir, stateFile, &body)
	if err != nil {
		s.logf("memoryreview: durum dosyası okunamadı, boş başlandı: %v", classOf(err))
		body = stateBody{}
	}
	if body.Chats == nil {
		body.Chats = map[string]*chatState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.enabled {
		return
	}
	if !s.loaded {
		s.state, s.loaded = body, true
	}
	for id, cs := range s.state.Chats {
		if cs.Count >= Threshold && s.running[id] == 0 {
			s.armLocked(id, s.delayLocked(cs, Silence))
		}
	}
}

// delayLocked is how long to wait before trying cs: the usual silence, or the
// time left of a retry wait if that is longer.
func (s *Service) delayLocked(cs *chatState, base time.Duration) time.Duration {
	if wait := cs.NextTryAt.Sub(s.clock.Now()); wait > base {
		return wait
	}
	return base
}

// Close stops the timers, cancels a review in flight, waits for it and for
// the state's last write.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for id := range s.timers {
		s.stopTimerLocked(id)
	}
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
	s.flush()
}

// SetEnabled turns the review on or off. Saved first; if that fails nothing
// changes. Off: the timers stop and a review in flight is cancelled and
// writes nothing more. On: the state is read and the chats over the
// threshold are armed.
func (s *Service) SetEnabled(on bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("memoryreview: closed")
	}
	s.mu.Unlock()
	if err := saveSetting(s.dir, on); err != nil {
		return err
	}
	s.mu.Lock()
	s.enabled = on
	if !on {
		for id := range s.timers {
			s.stopTimerLocked(id)
		}
		if s.stopRun != nil {
			s.stopRun()
		}
		s.mu.Unlock()
		// Off means nothing is written from here on: wait for a write that
		// had passed its last check.
		s.changes.barrier()
		return nil
	}
	s.mu.Unlock()
	s.activate()
	return nil
}

func (s *Service) stopTimerLocked(chat string) {
	if slot := s.timers[chat]; slot != nil {
		slot.timer.Stop()
		delete(s.timers, chat)
	}
}

func (s *Service) armLocked(chat string, d time.Duration) {
	s.stopTimerLocked(chat)
	if s.closed || !s.enabled {
		return
	}
	s.gen++
	gen := s.gen
	s.timers[chat] = &timerSlot{gen: gen, timer: s.clock.AfterFunc(d, func() { s.fire(chat, gen) })}
}

// TurnStarted tells the service a main chat turn of any kind started in chat:
// the chat is not quiet. Memory only.
func (s *Service) TurnStarted(chat string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.running[chat]++
	s.stopTimerLocked(chat)
}

// Counted is a turn the gateway counted as the person writing: its job and
// turn id.
type Counted struct {
	Job    Job
	TurnID string
}

// TurnFinished tells the service a turn ended in chat; counted is non-nil for
// a person's message that counts. Memory only: the state is written by the
// writer, never on the caller's path.
func (s *Service) TurnFinished(chat string, counted *Counted) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.running[chat] > 0 {
		s.running[chat]--
	}
	if s.running[chat] == 0 {
		delete(s.running, chat)
	}
	if !s.enabled || !s.loaded {
		return
	}
	cs := s.state.Chats[chat]
	if counted != nil {
		if cs == nil {
			cs = &chatState{}
			s.state.Chats[chat] = cs
		}
		cs.Job = counted.Job
		cs.Job.ChatID = chat
		cs.Count++
		cs.LastTurnAt = s.clock.Now() // before the eviction: the newest chat is never the oldest
		cs.PersonTurns = append(cs.PersonTurns, counted.TurnID)
		if len(cs.PersonTurns) > MaxPersonTurns {
			cs.PersonTurns = append([]string(nil), cs.PersonTurns[len(cs.PersonTurns)-MaxPersonTurns:]...)
		}
		s.evictLocked()
	}
	if cs != nil {
		cs.LastTurnAt = s.clock.Now()
		s.signal()
		if cs.Count >= Threshold && s.running[chat] == 0 {
			s.armLocked(chat, s.delayLocked(cs, Silence))
		}
	}
}

// evictLocked keeps state.json to MaxChats, dropping the chat quiet longest.
func (s *Service) evictLocked() {
	for len(s.state.Chats) > MaxChats {
		oldest, at := "", time.Time{}
		for id, cs := range s.state.Chats {
			if oldest == "" || cs.LastTurnAt.Before(at) {
				oldest, at = id, cs.LastTurnAt
			}
		}
		delete(s.state.Chats, oldest)
		s.stopTimerLocked(oldest)
	}
}

// fire is a chat's timer: the chat has been quiet. It starts a review when
// the turn is theirs (nothing running, no retry wait, no review in flight, the
// day's cap not spent).
func (s *Service) fire(chat string, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot := s.timers[chat]
	if s.closed || !s.enabled || slot == nil || slot.gen != gen {
		return
	}
	delete(s.timers, chat)
	cs := s.state.Chats[chat]
	if cs == nil || cs.Count < Threshold || s.running[chat] > 0 {
		return
	}
	now := s.clock.Now()
	if wait := cs.NextTryAt.Sub(now); wait > 0 {
		s.armLocked(chat, wait)
		return
	}
	if s.busy {
		s.armLocked(chat, BusyRetry)
		return
	}
	if wait := s.capWaitLocked(now); wait > 0 {
		s.armLocked(chat, wait)
		return
	}
	job, n := cs.Job, cs.Count
	turns := make(map[string]bool, len(cs.PersonTurns))
	for _, id := range cs.PersonTurns {
		turns[id] = true
	}
	ctx, stop := context.WithCancel(s.ctx)
	s.busy, s.stopRun = true, stop
	s.wg.Add(1)
	go s.run(ctx, stop, chat, job, n, turns)
}

// capWaitLocked is how long until a review may start under the daily cap: 0
// when one may.
func (s *Service) capWaitLocked(now time.Time) time.Duration {
	cutoff := now.Add(-24 * time.Hour)
	keep := s.state.Runs[:0]
	for _, at := range s.state.Runs {
		if at.After(cutoff) {
			keep = append(keep, at)
		}
	}
	s.state.Runs = keep
	if len(keep) < DailyCap {
		return 0
	}
	oldest := keep[0]
	for _, at := range keep {
		if at.Before(oldest) {
			oldest = at
		}
	}
	return oldest.Add(24*time.Hour).Sub(now) + time.Second
}

// mergeRoom is whether the daily cap has place for two calls: the review under
// way (counted at its end) and a merge before it.
func (s *Service) mergeRoom() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.state.Runs)+2 <= DailyCap
}

func (s *Service) run(ctx context.Context, stop context.CancelFunc, chat string, job Job, n int, turns map[string]bool) {
	defer s.wg.Done()
	rep := s.rv.review(ctx, job, n, turns)
	stop()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy, s.stopRun = false, nil
	now := s.clock.Now()
	if rep.called {
		s.state.Runs = append(s.state.Runs, now)
	}
	if rep.merged {
		s.state.Runs = append(s.state.Runs, now)
	}
	cs := s.state.Chats[chat]
	if cs != nil {
		switch rep.settle {
		case settleDone, settleDrop:
			cs.Count = max(0, cs.Count-n)
			cs.Failures, cs.NextTryAt = 0, time.Time{}
		case settleRetry:
			cs.NextTryAt = now.Add(RetryAfter)
		case settleFail:
			cs.Failures++
			if cs.Failures >= MaxFailures {
				cs.Count = max(0, cs.Count-n)
				cs.Failures, cs.NextTryAt = 0, time.Time{}
			} else {
				cs.NextTryAt = now.Add(RetryAfter)
			}
		}
	}
	if rep.settle != settleAbort && !rep.quiet && rep.result != "" {
		s.state.Last = &Last{At: now, Result: rep.result, Applied: rep.applied}
	}
	s.signal()
	if cs != nil && !s.closed && s.enabled && rep.settle != settleAbort && cs.Count >= Threshold && s.running[chat] == 0 {
		s.armLocked(chat, s.delayLocked(cs, Silence))
	}
}

// signal asks the writer for a state write; never blocks.
func (s *Service) signal() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Service) persistLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.kick:
			s.flush()
		case <-s.ctx.Done():
			return
		}
	}
}

// flush writes state.json now, when the state was read (a service that never
// read it has nothing of its own to write).
func (s *Service) flush() {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if !s.loaded {
		s.mu.Unlock()
		return
	}
	snap := stateBody{Chats: make(map[string]*chatState, len(s.state.Chats)), Runs: append([]time.Time(nil), s.state.Runs...)}
	if s.state.Last != nil {
		last := *s.state.Last
		snap.Last = &last
	}
	for id, cs := range s.state.Chats {
		c := *cs
		c.PersonTurns = append([]string(nil), cs.PersonTurns...)
		snap.Chats[id] = &c
	}
	s.mu.Unlock()
	if err := writeJSONAtomic(s.dir, stateFile, snap); err != nil {
		s.logf("memoryreview: durum yazılamadı: %v", classOf(err))
	}
}

// Count is how many person messages of chat are waiting for a review.
func (s *Service) Count(chat string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cs := s.state.Chats[chat]; cs != nil {
		return cs.Count
	}
	return 0
}

// Flush writes the state now (tests, shutdown).
func (s *Service) Flush() { s.flush() }

// Change is a record as the person sees it.
type Change struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Scope     string    `json:"scope"`
	File      string    `json:"file"`
	Action    string    `json:"action"`
	OldText   string    `json:"old_text,omitempty"`
	NewText   string    `json:"new_text,omitempty"`
	Status    string    `json:"status"`
	AgentID   string    `json:"-"`
	ProjectID int       `json:"-"`
}

// View is what GET answers.
type View struct {
	Enabled bool     `json:"enabled"`
	Last    *Last    `json:"last"`
	Changes []Change `json:"changes"`
	// Suggestions are the repeated tasks worth a skill (H4.2d).
	Suggestions []Suggestion `json:"suggestions"`
}

// View reads the state of the feature for the person: the switch, how the
// last review ended, the newest changes.
func (s *Service) View() (View, error) {
	s.mu.Lock()
	v := View{Enabled: s.enabled && !s.closed, Changes: []Change{}, Suggestions: []Suggestion{}}
	if s.state.Last != nil {
		last := *s.state.Last
		v.Last = &last
	}
	loaded := s.loaded
	s.mu.Unlock()
	if !loaded {
		// The state is read on demand for "last" when the switch is off.
		var body stateBody
		if found, err := readJSON(s.dir, stateFile, &body); err == nil && found && body.Last != nil {
			v.Last = body.Last
		}
	}
	recs, err := s.changes.list()
	if err != nil {
		return View{}, err
	}
	if found, err := s.tasks.suggestions(); err != nil {
		s.logf("memoryreview: %s okunamadı", tasksFile)
	} else if len(found) > 0 {
		v.Suggestions = found
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].At.After(recs[j].At) })
	for _, r := range recs {
		v.Changes = append(v.Changes, Change{ID: r.ID, At: r.At, Scope: scopeName(r), File: r.File,
			Action: r.Action, OldText: r.Old, NewText: r.New, Status: r.Status})
	}
	return v, nil
}

// scopeName is the layer a change was written to.
func scopeName(r Record) string { return r.Layer }

// Undo reverses one change. ErrNotFound, ErrChanged and ErrFull are the
// answers the person is told; anything else is an internal error. Works with
// the switch off.
func (s *Service) Undo(id string) error { return s.changes.undo(s.store, id) }
