//go:build !linux && !windows

package proc

import "syscall"

// tie does nothing here; only Linux tells a process that its runner died.
func tie(*syscall.SysProcAttr) {}
