//go:build darwin

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// startupEnvironment returns the raw kern.procargs2 block of pid: argv and the
// environment the kernel stored at exec time, which any process of the same
// user can read.
func startupEnvironment(pid int) (string, error) {
	mib := [3]int32{1 /* CTL_KERN */, 49 /* KERN_PROCARGS2 */, int32(pid)}
	var size uintptr
	if _, _, e := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3, 0, uintptr(unsafe.Pointer(&size)), 0, 0); e != 0 {
		return "", fmt.Errorf("procargs2 size: %w", e)
	}
	buf := make([]byte, size)
	if _, _, e := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, 0); e != 0 {
		return "", fmt.Errorf("procargs2 read: %w", e)
	}
	return string(buf[:size]), nil
}
