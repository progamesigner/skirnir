//go:build !windows

package runner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/proc"
)

func TestWhatTheHarnessLeftRunningIsStoppedWithIt(t *testing.T) {
	leavesNothingRunning(t, "linger")
}

func TestWhatLeftTheHarnessGroupIsStoppedToo(t *testing.T) {
	onLinux(t)
	leavesNothingRunning(t, "detach")
}

func TestACommandInASessionOfItsOwnIsStoppedWithTheHarness(t *testing.T) {
	onLinux(t)
	e := newEnv(t)
	e.huginn.cancelAfter = 20
	same(t, e.attempt("l16", object{"prompt": "please busy"}, none)["error"], "cancelled in Huginn")
	if alive(e.left()) {
		t.Fatal("a command survived the harness that ran it")
	}
}

func TestWhatWasDetachedOnPurposeOutlivesTheTurn(t *testing.T) {
	onLinux(t)
	e := newEnv(t)
	same(t, e.attempt("l17", object{"prompt": "please daemon"}, none)["status"], "succeeded")
	pid := e.left()
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	if !alive(pid) {
		t.Fatal("a daemon ended with the turn that started it")
	}
}

func onLinux(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("only Linux shows what a process inherited")
	}
}

// left is the process the fake harness left running.
func (e *env) left() int {
	data, _ := os.ReadFile(e.path("work", "linger.pid"))
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		e.t.Fatal("the harness left no process:", err)
	}
	return pid
}

func alive(pid int) bool {
	time.Sleep(100 * time.Millisecond)
	return syscall.Kill(pid, 0) == nil
}

func leavesNothingRunning(t *testing.T, mode string) {
	t.Helper()
	e := newEnv(t)
	started := time.Now()
	result := e.attempt("l5", object{"prompt": "please " + mode}, none)
	same(t, result["status"], "succeeded")
	if time.Since(started) >= Grace {
		t.Fatal("waited on the output a leftover process held")
	}
	if alive(e.left()) {
		t.Fatal("what the harness left running survived it")
	}
}

func TestAnUnreadableFileInTheOutboxIsSetAside(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	e := newEnv(t)
	same(t, e.attempt("f5", object{"prompt": "locked"}, claimOptions{key: "conv:c3"})["status"], "succeeded")
	folder := e.folder("conv:c3")
	same(t, tree(t, folder, "undelivered"), []string{"secret.txt"})
	same(t, tree(t, folder, "outbox"), []string{})
}

func TestWorkspacesMadeUnderATightUmaskStayReachable(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	root := filepath.Join(t.TempDir(), "state", "workspaces")
	me := &proc.User{Name: "me", UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
	spaces := NewWorkspaces(root, time.Hour, me)
	_, release, err := spaces.Hold(context.Background(), "k")
	if err != nil {
		t.Fatal(err)
	}
	release()
	for _, dir := range []string{root, filepath.Dir(root)} {
		info, _ := os.Stat(dir)
		same(t, info.Mode().Perm(), os.FileMode(0o711))
	}
}
