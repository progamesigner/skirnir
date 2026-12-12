//go:build windows

package proc

import (
	"errors"
	"io/fs"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Group is a started process and the job object that holds it and its children.
type Group struct {
	job windows.Handle
}

// Prepare starts the command in a process group of its own; Windows has no run_as.
func Prepare(cmd *exec.Cmd, _ *User) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

// Start starts a prepared command inside a job that ends everything in it when closed.
func Start(cmd *exec.Cmd) (*Group, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil { //nolint:gosec // the API takes a pointer
		_ = windows.CloseHandle(job)
		return nil, err
	}
	// NOTE: what the harness starts before it joins the job stays outside it; harnesses
	// start nothing that early
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE,
		false, uint32(cmd.Process.Pid)) //nolint:gosec // a pid is never negative
	if err == nil {
		err = windows.AssignProcessToJobObject(job, process)
		_ = windows.CloseHandle(process)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = windows.CloseHandle(job)
		return nil, errors.Join(errors.New("the harness could not join its job"), err)
	}
	return &Group{job: job}, nil
}

// Stop ends the job: Windows has no signal a console harness would take to stop gently.
func (g *Group) Stop() { g.Kill() }

func (g *Group) Kill() { _ = windows.TerminateJobObject(g.job, 1) }

func (g *Group) Close() { _ = windows.CloseHandle(g.job) }

// Lookup is not offered on Windows; run Skírnir as its own user instead.
func Lookup(name string) (*User, error) {
	return nil, errors.New("run_as works on Linux only")
}

// NOTE: Windows has no FIFOs among files and no run_as, so neither check applies
const openFlags = 0

func ownedBy(fs.FileInfo, *User) bool { return true }

func enters(fs.FileInfo, *User) bool { return true }
