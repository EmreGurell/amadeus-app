package main

const exploreEnv = "AMADEUS_EXPLORE"

// exploreWebEnv is the environment switch of Explore's internet search (H3.5a).
const exploreWebEnv = "AMADEUS_EXPLORE_WEB"

// exploreEnabled is the single switch of the Explore tool (H6.3a): the -explore
// flag or AMADEUS_EXPLORE=1 (the local launcher cannot take a flag). Fixed for
// the gateway's lifetime, so a session's tool list stays the same between turns.
func exploreEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(exploreEnv))
}

// exploreWebEnabled is the switch of Explore's internet search (where=web): the
// -explore-web flag or AMADEUS_EXPLORE_WEB=1, off by default, and only on top of
// Explore itself (exploreOn): without Explore there is no tool to give it to.
// Fixed for the gateway's lifetime like Explore.
func exploreWebEnabled(exploreOn, flagValue bool, getenv func(string) string) bool {
	return exploreOn && (flagValue || envTruthy(getenv(exploreWebEnv)))
}
