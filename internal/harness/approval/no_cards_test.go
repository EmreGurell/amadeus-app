package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// WithoutCards: an ask rule refuses the named tool with no card and no pause
// (WouldAsk), and asks about every other one as before.
func TestWithoutCards(t *testing.T) {
	path := filepath.Join(t.TempDir(), RulesFileName)
	if err := os.WriteFile(path, []byte(`{"version":1,"rules":[
		{"id":"sor-bildirim","tool":"NotifyUser","decision":"ask","reason":"önce sor"},
		{"id":"sor-dosya","tool":"SendFileToUser","decision":"ask","reason":"önce sor"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var asked []string
	asker := AskerFunc(func(_ context.Context, req Request) (Decision, error) {
		asked = append(asked, req.Tool)
		return DecisionOnce, nil
	})
	gate := NewGate(asker, WithRules(NewRuleSet(path, nil)), WithoutCards(tools.ToolNotifyUser))
	notice := tools.Call{ID: "c1", Name: tools.ToolNotifyUser, Input: json.RawMessage(`{"message":"bitti"}`)}
	if _, would := gate.WouldAsk(notice); would {
		t.Fatal("the turn would stop for it")
	}
	if ok, res := gate.Check(context.Background(), "s1", notice); ok || !strings.Contains(res.Output, "onay verecek kimse yok") {
		t.Fatalf("notice: %v %+v", ok, res)
	}
	file := tools.Call{ID: "c2", Name: tools.ToolSendFileToUser, Input: json.RawMessage(`{"files":["a.txt"]}`)}
	if ok, res := gate.Check(context.Background(), "s1", file); !ok || len(asked) != 1 || asked[0] != tools.ToolSendFileToUser {
		t.Fatalf("file: %v %+v, asked %v", ok, res, asked)
	}
	// A card a tool opens itself is refused the same way: nobody would answer it.
	if out := gate.ConfirmAs(context.Background(), "s1", BrowserRule, RiskExternal, notice, "x"); out.Allowed || len(asked) != 1 || !strings.Contains(out.Result.Output, "onay verecek kimse yok") {
		t.Fatalf("own card: %+v, asked %v", out, asked)
	}
	if out := gate.ConfirmAs(context.Background(), "s1", BrowserRule, RiskExternal, file, "x"); !out.Allowed || len(asked) != 2 {
		t.Fatalf("another tool's own card: %+v, asked %v", out, asked)
	}
	asked = asked[:1]
	// With no rule on it the notice runs.
	free := NewGate(asker, WithoutCards(tools.ToolNotifyUser))
	if ok, res := free.Check(context.Background(), "s1", notice); !ok || len(asked) != 1 {
		t.Fatalf("no rule: %v %+v, asked %v", ok, res, asked)
	}
}
