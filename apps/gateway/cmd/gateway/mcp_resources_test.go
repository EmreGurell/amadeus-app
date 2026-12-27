package main

import "testing"

// H8.3: -mcp-resources is off by default and the environment turns it on.
func TestMCPResourcesSwitch(t *testing.T) {
	none := func(string) string { return "" }
	if mcpResourcesDefault || mcpResourcesEnabled(false, none) {
		t.Fatal("on by default")
	}
	if !mcpResourcesEnabled(true, none) {
		t.Fatal("the flag did not turn it on")
	}
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "AMADEUS_MCP_RESOURCES" {
				return v
			}
			return ""
		}
	}
	if !mcpResourcesEnabled(false, env("1")) || !mcpResourcesEnabled(false, env("true")) {
		t.Fatal("the environment did not turn it on")
	}
	if mcpResourcesEnabled(false, env("0")) || mcpResourcesEnabled(false, env("")) {
		t.Fatal("0 or empty turned it on")
	}
}
