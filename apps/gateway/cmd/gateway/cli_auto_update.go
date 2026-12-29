package main

import (
	"log"
	"slices"
	"strings"

	"amadeus/internal/accountauth"
	"amadeus/internal/cliupdate"
	"amadeus/internal/httpapi"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/turnregistry"
)

const cliAutoUpdateEnv = "AMADEUS_CLI_AUTO_UPDATE"

// cliAutoUpdateEnabled is the single switch for the CLI auto update: on by
// default, off with -cli-auto-update=false or AMADEUS_CLI_AUTO_UPDATE=0.
func cliAutoUpdateEnabled(flagValue bool, getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(cliAutoUpdateEnv))) {
	case "0", "false", "no", "off":
		return false
	}
	return flagValue
}

// newCLIUpdater returns nil, checking and installing nothing, when the switch
// is off. Nothing is installed while a chat turn runs, and a successful update
// drops that brand's cached model list so its new models show at once.
func newCLIUpdater(enabled bool, turns *turnregistry.Registry, catalog *modelcatalog.Catalog) *cliupdate.Updater {
	if !enabled {
		return nil
	}
	return cliupdate.New(cliupdate.Dependencies{
		Busy:      func() bool { return anyTurnRuns(turns.List()) },
		Install:   accountauth.Install,
		OnUpdated: catalog.InvalidateBrand,
		Logf:      log.Printf,
	})
}

// anyTurnRuns: the registry keeps a finished turn for a day, and that must not
// hold an update back.
func anyTurnRuns(turns []turnregistry.Info) bool {
	return slices.ContainsFunc(turns, func(turn turnregistry.Info) bool { return turn.State == "running" })
}

// cliUpdaterAPI hands the updater to the HTTP API. A nil *Updater must not
// become a non-nil interface, or the API would report the feature as on.
func cliUpdaterAPI(updater *cliupdate.Updater) httpapi.CLIUpdater {
	if updater == nil {
		return nil
	}
	return updater
}
