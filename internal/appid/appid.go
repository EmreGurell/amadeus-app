// Package appid knows the bundle id of the desktop app that runs this gateway.
package appid

import (
	"os"
	"regexp"
	"sync"
)

// Env is set by the desktop app for the services it starts.
const Env = "AMADEUS_APP_BUNDLE_ID"

var valid = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

func parse(id string) string {
	if len(id) > 155 || !valid.MatchString(id) {
		return ""
	}
	return id
}

// Installed is that bundle id; empty when it is not known.
var Installed = sync.OnceValue(func() string { return parse(os.Getenv(Env)) })
