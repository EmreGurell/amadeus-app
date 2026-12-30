package mcpclient

import (
	"os"

	"amadeus/internal/proctree"
)

// killServer reaches the server itself too: npx there is a batch file, and the
// process started is the cmd.exe running it.
func killServer(p *os.Process) error { return proctree.Kill(p) }
