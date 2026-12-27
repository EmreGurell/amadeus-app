package httpapi

import (
	"time"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/workflow"
)

// EnableWorkflow turns the Workflow tool on (the gateway's -workflow, H7.4a).
// Called once at start, before any turn is built.
func (d *HarnessDeps) EnableWorkflow() {
	if d == nil || d.Engine == nil {
		return
	}
	d.Engine.Workflow = &engine.WorkflowDeps{Host: workflow.NewHost()}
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
