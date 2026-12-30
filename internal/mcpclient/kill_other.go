//go:build !windows

package mcpclient

import "os"

func killServer(p *os.Process) error { return p.Kill() }
