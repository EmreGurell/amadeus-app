package main

import (
	"strings"
	"time"
)

// gatewayZoneName is the IANA name of the zone this machine is in, or "" when
// it cannot be told: the TZ variable when it names a zone, else where
// /etc/localtime points (zoneinfo/Europe/Istanbul). time.Local itself only
// says "Local". Used on a desktop gateway, whose zone is the user's; a server's
// is not, and nothing asks it there.
func gatewayZoneName(tzEnv string, readlink func(string) (string, error)) string {
	if name := strings.TrimPrefix(strings.TrimSpace(tzEnv), ":"); validZoneName(name) {
		return name
	}
	target, err := readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	const marker = "zoneinfo/"
	if i := strings.LastIndex(target, marker); i >= 0 {
		if name := target[i+len(marker):]; validZoneName(name) {
			return name
		}
	}
	return ""
}

func validZoneName(name string) bool {
	if name == "" || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}
