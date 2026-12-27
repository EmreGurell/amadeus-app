package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeSession is an in-memory stand-in for *mcpclient.Session - these
// tests are about Prepare's orchestration (atomicity, alias/classifier
// wiring), not about real subprocess/HTTP transport, which
// internal/mcpclient's own tests already cover.
type fakeSession struct {
	mu        sync.Mutex
	tools     []*mcp.Tool
	listErr   error
	callRes   *mcp.CallToolResult
	callErr   error
	closed    bool
	callCount int
	// sent is the JSON of the last call's arguments, as an SDK session
	// would put it on the wire.
	sent []byte
}

func (f *fakeSession) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.tools, nil
}

func (f *fakeSession) CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
	sent, _ := json.Marshal(arguments)
	f.mu.Lock()
	f.callCount++
	f.sent = sent
	f.mu.Unlock()
	return f.callRes, f.callErr
}

func (f *fakeSession) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func skillTable(t *testing.T, entries ...skills.Skill) *skills.Table {
	t.Helper()
	table := skills.New()
	for _, s := range entries {
		if err := table.Add(s); err != nil {
			t.Fatal(err)
		}
	}
	return table
}

func mcpSkill(id string, policy *skills.MCPPolicy) skills.Skill {
	return skills.Skill{
		ID: id, Name: id, Type: "mcp",
		Connection: map[string]any{"transport": "stdio", "command": "fake-" + id},
		MCPPolicy:  policy,
	}
}

func simplePolicy() *skills.MCPPolicy {
	return &skills.MCPPolicy{
		Version: 1, Revision: "r1",
		Servers: map[string]skills.MCPServerRules{
			"stdio": {
				Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
				Tools: map[string]skills.MCPToolRule{
					"read_thing": {Effect: "read", Approval: "auto"},
				},
			},
		},
	}
}

func dialerFor(t *testing.T, sessions map[string]*fakeSession) dialFunc {
	t.Helper()
	return func(ctx context.Context, skillID string, connection map[string]any) (session, error) {
		s, ok := sessions[skillID]
		if !ok {
			t.Fatalf("dial called for unexpected skill %q", skillID)
		}
		return s, nil
	}
}

func TestPrepareNoMCPSkillsReturnsUsableEmptyMediation(t *testing.T) {
	table := skillTable(t, skills.Skill{ID: "prompt-only", Name: "Prompt Only", Type: "prompt", Content: "x"})
	agent := agents.Agent{ID: "librarian", SkillIDs: []string{"prompt-only"}}

	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"}, dialerFor(t, nil))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(m.ExternalTools()) != 0 {
		t.Fatalf("Tools = %v, want none", m.ExternalTools())
	}
	res, ok, err := m.Dispatch(context.Background(), &noopRecorder{}, DispatchRequest{Alias: "anything"})
	if ok || err != nil {
		t.Fatalf("Dispatch on an empty mediation = (%+v, %v, %v), want (_, false, nil)", res, ok, err)
	}
	m.Close() // must not panic on an empty session map
}

func TestPrepareEmptyPlanHonorsStoppedContext(t *testing.T) {
	table := skillTable(t, skills.Skill{ID: "prompt-only", Name: "Prompt Only", Type: "prompt", Content: "x"})
	req := PrepareRequest{
		Agent:  agents.Agent{ID: "librarian", SkillIDs: []string{"prompt-only"}},
		Skills: table, Workdir: "/w",
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, release := context.WithTimeout(context.Background(), 0)
	defer release()

	for name, tc := range map[string]struct {
		ctx  context.Context
		want error
	}{
		"cancelled": {cancelled, context.Canceled},
		"expired":   {expired, context.DeadlineExceeded},
		"live":      {context.Background(), nil},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := prepare(tc.ctx, req, dialerFor(t, nil))
			if !errors.Is(err, tc.want) {
				t.Fatalf("prepare error = %v, want %v", err, tc.want)
			}
			if (m == nil) != (tc.want != nil) {
				t.Fatalf("prepare mediation = %+v with error %v", m, err)
			}
			if m != nil {
				m.Close()
			}
		})
	}
}

func TestPrepareDialsEveryBindingAndDiscoversTools(t *testing.T) {
	table := skillTable(t, mcpSkill("penpot", simplePolicy()))
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot"}}
	fake := &fakeSession{tools: []*mcp.Tool{
		{Name: "read_thing", Description: "reads", InputSchema: map[string]any{"type": "object"}},
	}}

	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"},
		dialerFor(t, map[string]*fakeSession{"penpot": fake}))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(m.ExternalTools()) != 1 || m.ExternalTools()[0].Description != "reads" {
		t.Fatalf("Tools = %+v, want the one discovered tool", m.ExternalTools())
	}
	var schema map[string]any
	if err := json.Unmarshal(m.ExternalTools()[0].InputSchema, &schema); err != nil || schema["type"] != "object" {
		t.Fatalf("InputSchema = %s, want the marshaled live schema", m.ExternalTools()[0].InputSchema)
	}
}

// A server that cannot be opened is left out with a warning; the others work,
// and nothing of it can be dispatched.
func TestPrepareGoesOnWithoutAServerThatDoesNotOpen(t *testing.T) {
	for name, fail := range map[string]func() (session, error){
		"dial": func() (session, error) { return nil, errors.New("connection refused") },
		"list": func() (session, error) { return &fakeSession{listErr: errors.New("upstream unreachable")}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			table := skillTable(t, mcpSkill("penpot", simplePolicy()), mcpSkill("context7", simplePolicy()))
			agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot", "context7"}}
			good := toolSession("read_thing")
			m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"},
				func(_ context.Context, skillID string, _ map[string]any) (session, error) {
					if skillID == "penpot" {
						return fail()
					}
					return good, nil
				})
			if err != nil {
				t.Fatalf("prepare: %v, want the turn to go on", err)
			}
			if got := m.ExternalTools(); len(got) != 1 || m.Aliases.ByAlias[got[0].Alias].SkillID != "context7" {
				t.Fatalf("tools %+v, want context7's one", got)
			}
			ws := m.Warnings()
			if len(ws) != 1 || ws[0].Reason != reasonUnreachable || ws[0].Connector != connectorName(table, "penpot") {
				t.Fatalf("warnings %+v", ws)
			}
			if good.isClosed() {
				t.Fatal("the working server's session was closed")
			}
			if _, ok, err := m.Dispatch(context.Background(), noopRecorder{}, DispatchRequest{Alias: m.ExternalTools()[0].Alias}); !ok || err != nil {
				t.Fatalf("dispatch = %v, %v", ok, err)
			}
			m.Close()
			if !good.isClosed() {
				t.Fatal("Close left the session open")
			}
		})
	}
}

// Every server down: an empty Mediation, a warning each, in the agent's order.
func TestPrepareWithEveryServerDown(t *testing.T) {
	table := skillTable(t, mcpSkill("penpot", simplePolicy()), mcpSkill("context7", simplePolicy()))
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot", "context7"}}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table},
		func(context.Context, string, map[string]any) (session, error) { return nil, errors.New("down") })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ws := m.Warnings()
	if len(m.ExternalTools()) != 0 || len(ws) != 2 || ws[0].Connector != connectorName(table, "penpot") {
		t.Fatalf("tools %+v warnings %+v", m.ExternalTools(), ws)
	}
}

// Servers are dialed at once: neither of these answers before both are asked.
func TestPrepareDialsServersTogether(t *testing.T) {
	table := skillTable(t, mcpSkill("a", simplePolicy()), mcpSkill("b", simplePolicy()))
	agent := agents.Agent{ID: "x", SkillIDs: []string{"a", "b"}}
	var both sync.WaitGroup
	both.Add(2)
	shorten(t, 5*time.Second, time.Minute)
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table},
		func(ctx context.Context, _ string, _ map[string]any) (session, error) {
			both.Done()
			met := make(chan struct{})
			go func() { both.Wait(); close(met) }()
			select {
			case <-met:
				return toolSession("read_thing"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if len(m.Warnings()) != 0 || len(m.ExternalTools()) != 2 {
		t.Fatalf("tools %+v warnings %+v", m.ExternalTools(), m.Warnings())
	}
}

func TestPrepareFailsOnBindingPlanIssues(t *testing.T) {
	table := skillTable(t, mcpSkill("penpot", simplePolicy()))
	// Assigning a skill id that was never added to the table produces a
	// missing_skill plan Issue - Prepare must fail before dialing anything.
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot", "does-not-exist"}}

	_, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"},
		func(ctx context.Context, skillID string, connection map[string]any) (session, error) {
			t.Fatalf("dial called (%q) despite a binding plan issue - should have failed before dialing", skillID)
			return nil, nil
		})
	if err == nil {
		t.Fatal("prepare succeeded despite a missing-skill plan issue, want an error")
	}
}

func TestDispatchRoutesToTheRightSessionAndAudits(t *testing.T) {
	table := skillTable(t, mcpSkill("penpot", simplePolicy()))
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot"}}
	fake := &fakeSession{
		tools:   []*mcp.Tool{{Name: "read_thing"}},
		callRes: &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}},
	}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"},
		dialerFor(t, map[string]*fakeSession{"penpot": fake}))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	alias := m.ExternalTools()[0].Alias

	rec := &countingRecorder{}
	res, ok, err := m.Dispatch(context.Background(), rec, DispatchRequest{Alias: alias, Arguments: map[string]any{}})
	if !ok || err != nil {
		t.Fatalf("Dispatch = (_, %v, %v), want ok=true err=nil", ok, err)
	}
	if res.IsError {
		t.Fatalf("res = %+v, want success", res)
	}
	if fake.callCount != 1 {
		t.Fatalf("upstream called %d times, want 1", fake.callCount)
	}
	if rec.count != 2 { // begin + end
		t.Fatalf("audit events recorded = %d, want 2 (begin+end)", rec.count)
	}
}

func TestDispatchUnknownAliasFallsThrough(t *testing.T) {
	table := skillTable(t, mcpSkill("penpot", simplePolicy()))
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot"}}
	fake := &fakeSession{tools: []*mcp.Tool{{Name: "read_thing"}}}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"},
		dialerFor(t, map[string]*fakeSession{"penpot": fake}))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	_, ok, err := m.Dispatch(context.Background(), &noopRecorder{}, DispatchRequest{Alias: "Read"})
	if ok || err != nil {
		t.Fatalf("Dispatch(native tool name) = (_, %v, %v), want (false, nil)", ok, err)
	}
	if fake.callCount != 0 {
		t.Fatal("an unrecognized alias reached the upstream session")
	}
}

func TestCloseClosesEverySession(t *testing.T) {
	table := skillTable(t, mcpSkill("penpot", simplePolicy()), mcpSkill("context7", simplePolicy()))
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"penpot", "context7"}}
	p := &fakeSession{tools: []*mcp.Tool{{Name: "a"}}}
	c := &fakeSession{tools: []*mcp.Tool{{Name: "b"}}}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table, Workdir: "/w"},
		dialerFor(t, map[string]*fakeSession{"penpot": p, "context7": c}))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	m.Close()
	if !p.closed || !c.closed {
		t.Fatalf("p.closed=%v c.closed=%v, want both true", p.closed, c.closed)
	}
}

type noopRecorder struct{}

func (noopRecorder) Record(mcpapproval.AuditEvent) error { return nil }

type countingRecorder struct {
	mu    sync.Mutex
	count int
}

func (r *countingRecorder) Record(mcpapproval.AuditEvent) error {
	r.mu.Lock()
	r.count++
	r.mu.Unlock()
	return nil
}
