package proc

import "syscall"

// tie stops the process when the runner dies without stopping it.
func tie(attr *syscall.SysProcAttr) {
	// NOTE: sent when the starting thread ends; Go ends only threads that LockOSThread took
	attr.Pdeathsig = syscall.SIGTERM
}
