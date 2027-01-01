package httpapi

import (
	"context"
	"log"
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
)

// EnableWorkflow turns the Workflow tool on (the gateway's -workflow, H7.4a).
// Called once at start, before any turn is built.
func (d *HarnessDeps) EnableWorkflow() {
	if d == nil || d.Engine == nil {
		return
	}
	deps := &engine.WorkflowDeps{Host: workflow.NewHost()}
	if rooms := d.Engine.Room; rooms != nil {
		// Background runs (H7.4d). What the last gateway left running is over.
		if err := rooms.FailLostWorkflowRuns(context.Background(), workflowLostRun); err != nil {
			log.Printf("workflow: yarım kalan koşular kapatılamadı: %v", err)
		}
		deps.Runs = &tools.WorkflowRuns{Store: rooms, Wakes: func() bool { return d.subagentWake != nil }}
	}
	d.Engine.Workflow = deps
}

// workflowLostRun is the answer of a run that ended with its gateway.
const workflowLostRun = `{"status":"cancelled","result":null,"note":"gateway yeniden başladı, iş akışı yarım kaldı; o ana kadar ne yaptığı bilinmiyor"}`

// workflowRuns are the background runs; nil when there are none.
func (d *HarnessDeps) workflowRuns() *tools.WorkflowRuns {
	if d == nil || d.Engine == nil || d.Engine.Workflow == nil {
		return nil
	}
	return d.Engine.Workflow.Runs
}

// workflowShutdownWait bounds how long the shutdown waits for the cleanups.
const workflowShutdownWait = 5 * time.Second

// StopWorkflow kills the scripts still running (the gateway's shutdown) and
// waits for their directories to be removed. A no-op when it is off.
func StopWorkflow(d *HarnessDeps) {
	if d != nil && d.Engine != nil && d.Engine.Workflow != nil && d.Engine.Workflow.Host != nil {
		d.Engine.Workflow.Host.Shutdown(workflowShutdownWait)
	}
}
