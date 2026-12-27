package httpapi

import (
	"net/http"
	"sort"
)

// APIVersion is the wire-contract generation this gateway speaks. Bump it
// only for a breaking change to an existing route or payload; additive
// routes are announced through capabilities instead.
const APIVersion = 1

// MinClientAPI is the oldest client api_version this gateway still serves.
// A client whose own api_version is lower must refuse to talk to it.
const MinClientAPI = 1

// MetaPath is the unauthenticated discovery route (see docs/specs/11-gateway-uyumluluk-kapisi.md).
const MetaPath = "/v1/meta"

type metaResponse struct {
	APIVersion     int      `json:"api_version"`
	MinClientAPI   int      `json:"min_client_api"`
	Capabilities   []string `json:"capabilities"`
	GatewayVersion string   `json:"gateway_version"`
	// StorageBlocked is true while the OS refuses the gateway its state
	// directory. A bare flag: no path, no error text.
	StorageBlocked bool `json:"storage_blocked,omitempty"`
}

// WithStorageBlocked gives GET /v1/meta the storage_blocked flag. blocked is
// read on every request. Without this option the field never appears.
func WithStorageBlocked(blocked func() bool) HandlerOption {
	return func(config *handlerConfig) { config.storageBlocked = blocked }
}

// WithGatewayVersion sets the build version reported by GET /v1/meta.
func WithGatewayVersion(version string) HandlerOption {
	return func(config *handlerConfig) { config.gatewayVersion = version }
}

// handleMeta answers without credentials, so it carries nothing but the
// version numbers and capability names: no paths, accounts or user data.
func handleMeta(w http.ResponseWriter, req *http.Request, capabilities []string, gatewayVersion string, storageBlocked func() bool) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if gatewayVersion == "" {
		gatewayVersion = "dev"
	}
	writeJSON(w, http.StatusOK, metaResponse{
		APIVersion: APIVersion, MinClientAPI: MinClientAPI,
		Capabilities: capabilities, GatewayVersion: gatewayVersion,
		StorageBlocked: storageBlocked != nil && storageBlocked(),
	})
}

// withMeta serves MetaPath before the auth layer; everything else goes on.
func withMeta(next http.Handler, capabilities []string, gatewayVersion string, storageBlocked func() bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == MetaPath && req.Method != http.MethodOptions {
			handleMeta(w, req, capabilities, gatewayVersion, storageBlocked)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// gatewayCapabilities lists the optional feature groups actually mounted for
// this process, sorted so the response is stable.
func gatewayCapabilities(config handlerConfig, mem *MemoryDeps, agentTable bool, rooms *RoomsDeps, skills *SkillsDeps, harness *HarnessDeps) []string {
	caps := []string{"chat.stream", "chat.turns", "accounts", "receipts"}
	add := func(ok bool, name string) {
		if ok {
			caps = append(caps, name)
		}
	}
	add(config.attachments != nil, "attachments")
	add(config.vaultSearch != nil, "vault.search")
	add(config.modelCatalog != nil, "models")
	add(config.providerUsage != nil, "provider.usage")
	add(config.resources != nil, "system.resources")
	add(mem != nil, "memory")
	add(mem != nil && mem.Notes != nil, "notes")
	add(agentTable, "agents")
	add(rooms != nil, "rooms")
	add(skills != nil, "skills")
	add(harness != nil, "harness")
	// Only with the -chat-auto-resume switch on and its clock running.
	add(config.chatResumeOn, chatResumeCapability)
	// Only with the -chat-wakeup switch on and its clock running.
	add(config.chatWakeupOn, chatWakeupCapability)
	// Only with the -browser switch on (H9.1c).
	add(config.browserOn, chatBrowserCapability)
	// Its remembered logins (H9.1d), with the same switch.
	add(config.browserOn, browserLoginsCapability)
	// The sites and bots closed to it (H9.1d-2), the same.
	add(config.browserOn, browserRulesCapability)
	// computer.rules (H9.1g): which bots and apps the Computer tools have.
	add(config.computerOn, computerRulesCapability)
	// chat.computer (H9.1h): what a chat's bot does there, stopping it.
	add(config.computerOn, chatComputerCapability)
	// Only with the -memory-review switch on (H4.2a).
	add(config.memoryReviewOn, memoryReviewCapability)
	// Only with the -claude-import switch on (H8.5a).
	add(config.claudeImport != nil, claudeImportCapability)
	// With the same switch, and the chats' records to move (H8.5b).
	add(config.claudeImport != nil && config.chatSessions != nil, accountMoveCapability)
	// Only a journal that takes writes: a read-only open (newer schema) is not offered.
	add(config.chatJournal != nil && config.chatJournal.J != nil && !config.chatJournal.J.ReadOnly(), "chat.journal")
	sort.Strings(caps)
	return caps
}
