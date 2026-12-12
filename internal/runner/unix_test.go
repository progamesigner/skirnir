//go:build !windows

package runner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/proc"
)

func TestWhatTheHarnessLeftRunningIsStoppedWithIt(t *testing.T) {
	e := newEnv(t)
	started := time.Now()
	result := e.attempt("l5", object{"prompt": "please linger"}, none)
	same(t, result["status"], "succeeded")
	if time.Since(started) >= Grace {
		t.Fatal("waited on the output a leftover process held")
	}
	data, _ := os.ReadFile(e.path("work", "linger.pid"))
	pid, _ := strconv.Atoi(string(data))
	time.Sleep(100 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err == nil {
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
