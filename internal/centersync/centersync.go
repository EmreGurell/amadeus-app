// Package centersync keeps this gateway's agent, skill and account rosters
// equal to the centre's (dashboard-backend, Amadeus#27 6a-2). The centre is
// the single source of truth; this environment only ever PULLS. The loop
// polls GET /sync/state - a small fingerprint of the configuration
// collections - and refetches the full rosters only when the fingerprint
// moves, then swaps each table atomically, materializes skills whose
// content changed, and refreshes the on-disk caches the next restart
// bootstraps from.
//
// The dashboard-backend's older push path (PUT /v1/agents etc.) keeps
// working during the transition; when both are active the pull simply
// re-applies what the push already applied. It stops mattering once
// clients talk to the centre directly (6a-3).
//
// Amadeus#27 6a-4 adds a live channel on top: the syncer also holds the
// centre's SSE change stream open and wakes the poll loop the moment a
// roster collection changes, so an edit at the centre reaches this
// environment in about a second instead of within one poll interval. The
// poll stays as the safety net - if the stream is down, misrouted by a
// proxy, or drops an event, the fingerprint still catches up.
package centersync

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/skills"
)

// PollInterval matches the environment heartbeat cadence; a change at the
// centre reaches every environment within one interval.
const PollInterval = 30 * time.Second

// State is GET /sync/state's body. Only Version is compared; the rest is
// logged so a moving version is explainable.
type State struct {
	Version     string          `json:"version"`
	Agents      json.RawMessage `json:"agents"`
	Skills      json.RawMessage `json:"skills"`
	Accounts    json.RawMessage `json:"accounts"`
	AgentSkills json.RawMessage `json:"agent_skills"`
}

// Tables are the live rosters the router and HTTP API read from; the
// syncer swaps their contents in place so every holder sees the update.
type Tables struct {
	Agents   *agents.Table
	Skills   *skills.Table
	Accounts *accounts.Table
}

// Paths are the crash-safe caches Bootstrap reads at the next start.
// Empty disables that cache's refresh.
type Paths struct {
	AgentsCache   string
	SkillsCache   string
	AccountsCache string
	SkillsBaseDir string
}

// Fetchers abstract the roster GETs so tests can stub them; production
// uses the packages' own FetchFromDashboard.
type Fetchers struct {
	Agents   func(ctx context.Context, baseURL, token string) (*agents.Table, error)
	Skills   func(ctx context.Context, baseURL, token string) (*skills.Table, error)
	Accounts func(ctx context.Context, baseURL, token string) (*accounts.Table, error)
}

// DefaultFetchers wires the real dashboard GETs.
func DefaultFetchers() Fetchers {
	return Fetchers{Agents: agents.FetchFromDashboard, Skills: skills.FetchFromDashboard, Accounts: accounts.FetchFromDashboard}
}

// Collections whose change events mean "this environment's rosters may be
// stale". Everything else the centre records (tasks, rules, chat sessions)
// belongs to the clients, not to a gateway, and must not wake it.
var rosterCollections = map[string]bool{
	"agents":       true,
	"skills":       true,
	"accounts":     true,
	"agent_skills": true,
}

// Syncer polls the centre and applies changes. Construct with New.
type Syncer struct {
	centerURL   string
	token       string
	tables      Tables
	paths       Paths
	fetch       Fetchers
	client      *http.Client
	logf        func(string, ...any)
	materialize func(ctx context.Context, skill skills.Skill, baseDir string) (string, error)
	lastVersion string
	// failures counts consecutive failed ticks for log throttling: the
	// first failure is logged, then every logEvery-th, so a centre that is
	// down for hours produces one line per ~10 minutes, not one per poll.
	failures int
	// wake carries "the centre says something changed" from the stream
	// goroutine to the poll loop, which owns every field above. Buffered by
	// one: a burst of events collapses into a single extra tick, and the
	// stream never blocks on a busy loop.
	wake chan struct{}
	// streamClient has no overall timeout - the response body is meant to
	// stay open for hours. A stalled connect or a centre that accepts the
	// socket and never answers is caught by the transport's own timeouts,
	// silence after that by streamIdleTimeout.
	streamClient *http.Client
	// streamFailures is the stream goroutine's own throttle counter; the
	// poll loop's `failures` belongs to another goroutine.
	streamFailures int
}

const logEvery = 20

// A stream that produces nothing at all - no event, not even the centre's
// 25 s comment ping - is treated as dead and reconnected. Two missed pings
// is the threshold: a single slow moment must not drop a healthy stream.
const streamIdleTimeout = 60 * time.Second

// Reconnect backoff. The floor keeps a flapping centre from turning into a
// reconnect loop; the ceiling keeps a long outage from parking the stream
// for minutes after the centre is back (the poll covers that window anyway).
const (
	streamRetryMin = 1 * time.Second
	streamRetryMax = 30 * time.Second
)

// streamTransport is the default transport plus a response-header deadline.
// Without it a proxy that accepts the connection and then goes silent leaves
// Do blocked forever - the stream's own idle watchdog cannot help, because
// it is only armed once the response headers are in.
func streamTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return transport
}

// New builds a Syncer. logf receives one line per applied change and per
// failure.
func New(centerURL, token string, tables Tables, paths Paths, fetch Fetchers, logf func(string, ...any)) (*Syncer, error) {
	if strings.TrimSpace(centerURL) == "" {
		return nil, errors.New("centersync: centre URL is required")
	}
	if tables.Agents == nil || tables.Skills == nil || tables.Accounts == nil {
		return nil, errors.New("centersync: all three tables are required")
	}
	if fetch.Agents == nil || fetch.Skills == nil || fetch.Accounts == nil {
		return nil, errors.New("centersync: all three fetchers are required")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Syncer{
		centerURL:    strings.TrimRight(centerURL, "/"),
		token:        token,
		tables:       tables,
		paths:        paths,
		fetch:        fetch,
		client:       &http.Client{Timeout: 15 * time.Second},
		streamClient: &http.Client{Transport: streamTransport()},
		logf:         logf,
		materialize:  skills.Materialize,
		wake:         make(chan struct{}, 1),
	}, nil
}

// Run syncs until ctx ends. The first tick happens immediately so a
// gateway that bootstrapped from a stale cache converges without waiting a
// full interval; after that the loop reacts to the centre's change stream
// and, independently of it, keeps polling the fingerprint.
//
// Every roster write happens here, in one goroutine: the stream only ever
// asks for a tick. That is why no lock guards lastVersion or the tables.
func (s *Syncer) Run(ctx context.Context) {
	s.tick(ctx)
	go s.watch(ctx)
	ticker := time.NewTicker(PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
		case <-s.wake:
			s.tick(ctx)
		}
	}
}

// watch keeps the centre's change stream open, reconnecting with backoff.
// The cursor lives only in memory: a restarted gateway re-reads the whole
// fingerprint on its first tick anyway, so resuming a cursor across
// restarts would buy nothing.
func (s *Syncer) watch(ctx context.Context) {
	cursor := ""
	retry := streamRetryMin
	for ctx.Err() == nil {
		last, frames, err := s.stream(ctx, cursor)
		if last != "" {
			cursor = last
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.streamFailures++
			if s.streamFailures == 1 || s.streamFailures%logEvery == 0 {
				s.logf("centersync: olay akışı koptu: %v (ardışık %d, %s sonra yeniden)", err, s.streamFailures, retry)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
		// The centre always sends a `ready` frame, so frames==1 is "200,
		// announced, dropped" - the case backoff exists for. Anything past
		// that (a ping, a change, a reset) means the stream actually lived.
		if frames > 1 {
			retry = streamRetryMin
		} else if retry < streamRetryMax {
			retry *= 2
		}
	}
}

// stream holds one connection open until it ends, waking the poll loop on
// every roster change. Returns the last cursor it saw (so a reconnect
// resumes exactly where this connection stopped) and how many frames this
// particular connection delivered.
func (s *Syncer) stream(ctx context.Context, cursor string) (string, int, error) {
	url := s.centerURL + "/events/stream"
	if cursor != "" {
		url += "?cursor=" + cursor
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.streamClient.Do(req)
	if err != nil {
		// A shutdown cancels this request; that is not a stream failure.
		if ctx.Err() != nil {
			return cursor, 0, nil
		}
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return "", 0, fmt.Errorf("GET /events/stream: status %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	if s.streamFailures > 0 {
		s.logf("centersync: olay akışı yeniden kuruldu (%d başarısız denemeden sonra)", s.streamFailures)
		s.streamFailures = 0
	}

	// A dead TCP connection can leave a read blocked forever; the centre's
	// ping is what proves the stream is still there. The timer is reset by
	// every line, ping included.
	idle := time.AfterFunc(streamIdleTimeout, cancel)
	defer idle.Stop()

	reader := bufio.NewReader(resp.Body)
	last := cursor
	frames := 0
	var name, data string
	for {
		line, err := reader.ReadString('\n')
		idle.Reset(streamIdleTimeout)
		if line != "" {
			if id, changed, done := s.consumeLine(strings.TrimRight(line, "\r\n"), &name, &data); done {
				frames++
				if id != "" {
					last = id
				}
				if changed {
					s.requestTick()
				}
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return last, frames, nil
			}
			if errors.Is(err, io.EOF) {
				return last, frames, errors.New("centre closed the event stream")
			}
			return last, frames, err
		}
	}
}

// consumeLine folds one SSE line into the frame being assembled. It reports
// the frame's cursor and whether it asks for a sync, once the blank line
// that terminates a frame arrives.
func (s *Syncer) consumeLine(line string, name, data *string) (id string, changed, done bool) {
	switch {
	case line == "":
		// End of frame.
		defer func() { *name, *data = "", "" }()
		return s.classifyFrame(*name, *data)
	case strings.HasPrefix(line, ":"):
		// Comment - the keep-alive ping.
		return "", false, false
	case strings.HasPrefix(line, "event:"):
		*name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
	case strings.HasPrefix(line, "data:"):
		*data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	}
	// id: lines are read from the payload instead (the centre puts the same
	// value in both), so a malformed frame cannot advance the cursor.
	return "", false, false
}

func (s *Syncer) classifyFrame(name, data string) (id string, changed, done bool) {
	var payload struct {
		ID         int64  `json:"id"`
		Collection string `json:"collection"`
		Cursor     int64  `json:"cursor"`
	}
	if data != "" {
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			s.logf("centersync: olay çözümlenemedi (%s): %v", name, err)
			return "", false, true
		}
	}
	switch name {
	case "change":
		if payload.ID == 0 {
			return "", false, true
		}
		return fmt.Sprint(payload.ID), rosterCollections[payload.Collection], true
	case "ready":
		return cursorString(payload.Cursor), false, true
	case "reset":
		// The centre pruned the events this environment missed, so what
		// changed in between is unknowable - resync unconditionally.
		return cursorString(payload.Cursor), true, true
	}
	return "", false, true
}

func cursorString(cursor int64) string {
	if cursor <= 0 {
		return ""
	}
	return fmt.Sprint(cursor)
}

// requestTick asks the poll loop for one extra tick. Never blocks: a tick
// is already pending if the buffer is full, and that pending tick will see
// whatever this event was about.
func (s *Syncer) requestTick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// tick is one poll: fingerprint, and a full apply if it moved. Errors are
// logged and retried next tick; lastVersion only advances after a
// successful apply, so a failed refetch is retried on the next tick even
// if the centre is otherwise quiet.
func (s *Syncer) tick(ctx context.Context) {
	state, err := s.fetchState(ctx)
	if err != nil {
		s.fail("centersync: durum sorgusu başarısız: %v", err)
		return
	}
	if state.Version == s.lastVersion {
		s.failures = 0
		return
	}
	changed, err := s.Apply(ctx)
	if err != nil {
		s.fail("centersync: uygulama başarısız (sürüm %s): %v", state.Version, err)
		return
	}
	if s.failures > 0 {
		s.logf("centersync: merkez yeniden ulaşılabilir (%d başarısız denemeden sonra)", s.failures)
	}
	s.failures = 0
	s.lastVersion = state.Version
	s.logf("centersync: merkez sürümü %s uygulandı (%s)", state.Version, changed)
}

func (s *Syncer) fail(format string, args ...any) {
	s.failures++
	if s.failures == 1 || s.failures%logEvery == 0 {
		s.logf(format+" (ardışık %d)", append(args, s.failures)...)
	}
}

// Apply fetches all three rosters and swaps them in. All three fetches
// must succeed before anything is applied - a partially updated set of
// tables (new agents referring to skills the old skill table lacks) is
// worse than the previous consistent one. Returns a short human summary.
func (s *Syncer) Apply(ctx context.Context) (string, error) {
	newAgents, err := s.fetch.Agents(ctx, s.centerURL, s.token)
	if err != nil {
		return "", err
	}
	newSkills, err := s.fetch.Skills(ctx, s.centerURL, s.token)
	if err != nil {
		return "", err
	}
	newAccounts, err := s.fetch.Accounts(ctx, s.centerURL, s.token)
	if err != nil {
		return "", err
	}

	// Accounts are what this environment can run turns with; an empty
	// roster from the centre while we hold a non-empty one is far more
	// likely a wrong -center-url (a fresh backend) than a deliberate
	// "remove every account", and applying it would leave the environment
	// unable to run anything. Refuse and keep polling (Sonnet review).
	accountList := newAccounts.List()
	if len(accountList) == 0 && s.tables.Accounts.Len() > 0 {
		return "", errors.New("accounts: centre returned an empty roster while this environment has accounts; refusing to wipe them")
	}

	// Skills first: an agent that gains a skill in this same sync must find
	// it materialized by the time the agent table advertises it.
	oldSkills := indexSkills(s.tables.Skills.List())
	skillList := newSkills.List()
	if err := s.tables.Skills.ReplaceAll(skillList); err != nil {
		return "", fmt.Errorf("skills: %w", err)
	}
	materialized := 0
	for _, sk := range skillList {
		if old, ok := oldSkills[sk.ID]; ok && reflect.DeepEqual(old, sk) {
			continue
		}
		if _, err := s.materialize(ctx, sk, s.paths.SkillsBaseDir); err != nil {
			// One broken skill (a repo that vanished) must not block the
			// rest of the roster - same policy as skills.MaterializeAll.
			s.logf("centersync: skill %s materialize edilemedi: %v", sk.ID, err)
			continue
		}
		materialized++
	}
	// A skill the centre removed leaves the table above; its materialized
	// directory would otherwise stay on disk forever on every environment.
	newSkillIDs := indexSkills(skillList)
	for id := range oldSkills {
		if _, still := newSkillIDs[id]; still {
			continue
		}
		if err := skills.Cleanup(id, s.paths.SkillsBaseDir); err != nil {
			s.logf("centersync: kaldırılan skill %s dizini silinemedi: %v", id, err)
		}
	}

	// The centre is the authority on the roster, so an account this
	// environment added directly (POST /v1/accounts) and the centre does
	// not know IS removed here - but never silently: every id that
	// appears or disappears is logged by name.
	added, removed := diffAccountIDs(s.tables.Accounts.List(), accountList)
	if err := s.tables.Accounts.ReplaceAll(accountList); err != nil {
		return "", fmt.Errorf("accounts: %w", err)
	}
	if len(added) > 0 || len(removed) > 0 {
		s.logf("centersync: hesap roster'ı değişti: eklendi %v, kaldırıldı %v", added, removed)
	}
	if err := s.tables.Agents.ReplaceAll(newAgents.List()); err != nil {
		return "", fmt.Errorf("agents: %w", err)
	}

	if s.paths.SkillsCache != "" {
		if err := skills.SaveCache(s.tables.Skills, s.paths.SkillsCache); err != nil {
			s.logf("centersync: skills cache yazılamadı: %v", err)
		}
	}
	if s.paths.AccountsCache != "" {
		if err := accounts.SaveCache(s.tables.Accounts, s.paths.AccountsCache); err != nil {
			s.logf("centersync: accounts cache yazılamadı: %v", err)
		}
	}
	if s.paths.AgentsCache != "" {
		if err := agents.SaveCache(s.tables.Agents, s.paths.AgentsCache); err != nil {
			s.logf("centersync: agents cache yazılamadı: %v", err)
		}
	}
	return fmt.Sprintf("%d ajan, %d skill (%d materialize), %d hesap", s.tables.Agents.Len(), len(skillList), materialized, s.tables.Accounts.Len()), nil
}

func diffAccountIDs(before, after []accounts.Account) (added, removed []string) {
	was := make(map[string]bool, len(before))
	for _, a := range before {
		was[a.ID] = true
	}
	now := make(map[string]bool, len(after))
	for _, a := range after {
		now[a.ID] = true
		if !was[a.ID] {
			added = append(added, a.ID)
		}
	}
	for _, a := range before {
		if !now[a.ID] {
			removed = append(removed, a.ID)
		}
	}
	return added, removed
}

func indexSkills(list []skills.Skill) map[string]skills.Skill {
	m := make(map[string]skills.Skill, len(list))
	for _, sk := range list {
		m[sk.ID] = sk
	}
	return m
}

func (s *Syncer) fetchState(ctx context.Context) (State, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.centerURL+"/sync/state", nil)
	if err != nil {
		return State{}, err
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return State{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return State{}, fmt.Errorf("GET /sync/state: status %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	var state State
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		return State{}, fmt.Errorf("GET /sync/state: decode: %w", err)
	}
	if state.Version == "" {
		return State{}, errors.New("GET /sync/state: empty version")
	}
	return state, nil
}
