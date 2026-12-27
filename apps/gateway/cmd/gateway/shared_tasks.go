package main

const sharedTasksEnv = "AMADEUS_SHARED_TASKS"

// sharedTasksEnabled is the single switch of the shared task board (H6.2c): the
// -shared-tasks flag or AMADEUS_SHARED_TASKS=1 (the local launcher cannot take
// a flag). Fixed for the gateway's lifetime, so a session's tool list stays
// the same between turns.
func sharedTasksEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(sharedTasksEnv))
}
