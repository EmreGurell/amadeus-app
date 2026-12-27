package httpapi

import (
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/namescan"
)

// The native main chat (chat_native*.go and the native half of the attachment
// capability answer) decides nothing on a model, brand or adapter name: what a
// model can do is modelcaps' (harness/model_names_test.go, H3.1d). Which
// agents it serves is accounts.NativeOnlyBrand, a kind condition (the preset
// table), not a name. The bridge branches of the shared files are not read.
func TestNativeChatDecidesNothingOnNames(t *testing.T) {
	// Per file and enclosing function, the findings that are not capability
	// decisions, and why. None compares with a name literal.
	const (
		sameTarget = "the chat's record or the request names the same agent brand: an identity check, no name in it"
		sameRule   = "a failover account is compatible when it is the same brand, endpoint and model: equality, no name in it"
		agentModel = "the agent's model counts on its own account kind (NativeOnlyBrand, the preset table) and brand; the same rule as accounts.Account.NativeModel"
	)
	allowed := map[string]map[string]string{
		"attachment_capabilities.go": {
			`nativeChatAttachmentCapabilities: call strings.ToLower(agent.Brand)`: sameTarget,
			`nativeChatAttachmentCapabilities: compare brand`:                     sameTarget,
		},
		"chat_native_failover.go": {
			`compatible: compare a.Brand`:                   sameRule,
			`compatible: compare r.model`:                   sameRule,
			`serves: compare built.Model`:                   sameRule,
			`chatRule: call strings.EqualFold(agent.Brand)`: agentModel,
			`chatRule: call strings.EqualFold(body.Brand)`:  agentModel,
		},
		"chat_native_sessions.go": {
			`validNativeChatMetadata: compare meta.Brand`: sameTarget,
		},
	}

	files, err := filepath.Glob("chat_native*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := namescan.Found{}
	read := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		findings, err := namescan.File(path, false)
		if err != nil {
			t.Fatal(err)
		}
		found.Add(path, findings)
		read++
	}
	if read == 0 {
		t.Fatal("nothing read")
	}
	findings, err := namescan.File("attachment_capabilities.go", false, "nativeChatAttachmentCapabilities", "nativeChatAttachmentReason")
	if err != nil {
		t.Fatal(err)
	}
	found.Add("attachment_capabilities.go", findings)
	namescan.Check(t, found, allowed, "modelcaps")
}
