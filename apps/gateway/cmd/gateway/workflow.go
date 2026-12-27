package main

const workflowEnv = "AMADEUS_WORKFLOW"

// workflowEnabled is the single switch of the Workflow tool (H7.4a): the
// -workflow flag or AMADEUS_WORKFLOW=1. Off by default and fixed for the
// gateway's lifetime, so a session's tool list stays the same between turns.
func workflowEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(workflowEnv))
}
