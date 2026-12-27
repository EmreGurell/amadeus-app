//go:build linux

package main

import (
	"fmt"
	"os"
)

// startupEnvironment returns /proc/<pid>/environ, the environment the kernel
// stored at exec time (what `ps e` shows to any process of the same user).
func startupEnvironment(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	return string(data), err
}
