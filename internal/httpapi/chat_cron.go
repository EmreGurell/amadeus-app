package httpapi

import (
	"context"

	"amadeus/internal/harness/tools"
)

// chatAutomationHost is the host of the cron tools (CronList, H7.2a; CronCreate
// and CronDelete, H7.2b) for a turn of the main chat sessionID, or nil: with
// -cron-tools off (HarnessDeps.Automations nil).
//
// With it on, EVERY turn of the main chat has the three tools, the same
// definitions each time (N4, the prompt cache's prefix), as the goal tools
// are: a turn the gateway starts itself (a goal's continuation, an automatic
// resume) and a compaction get a host whose Person is false, and the tools
// that write refuse there, saying nobody is reading. The sessions that never
// reach this function (sub-agents, group rooms, automation runs, queued turns
// of no room, /v1/harness, the raw /v1/mcp endpoint, amadeus chat) have none,
// so a scheduled run cannot make or read the schedule.
//
// outlet is the turn's own: the "scheduled" and "deleted" lines go to its
// stream and journal as user_notice, as NotifyUser's do, with no count of
// notices against the turn.
func chatAutomationHost(deps *HarnessDeps, sessionID, conversationID string, person bool, outlet *turnOutlet) *tools.AutomationHost {
	if deps == nil || deps.Automations == nil {
		return nil
	}
	return &tools.AutomationHost{
		Backend: deps.Automations, SessionID: sessionID, ConversationID: conversationID, Runner: deps.AutomationRunner, Timezone: deps.AutomationTimezone, Person: person,
		Notice: func(_ context.Context, n tools.Notice) error { return outlet.publish(userNoticeEvent(n)) },
	}
}
