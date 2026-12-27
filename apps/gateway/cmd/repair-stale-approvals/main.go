// repair-stale-approvals previews or closes unresolved approvals whose own turn
// is already terminal. Stop the gateway and back up events.db before -apply.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"amadeus/internal/harness/sessionlog"
)

func main() {
	path := flag.String("db", "", "existing harness events.db path (required)")
	apply := flag.Bool("apply", false, "commit closure events; default is a read-only preview")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	events, err := sessionlog.RepairStaleApprovals(context.Background(), *path, *apply)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(struct {
			Applied bool               `json:"applied"`
			Count   int                `json:"count"`
			Events  []sessionlog.Event `json:"events"`
		}{*apply, len(events), events})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
