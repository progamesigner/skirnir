//go:build !windows

package harness

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAgyFailsOnAnMCPConfigTheRunReplacedWithAPipe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	os.Mkdir(filepath.Join(cwd, ".agents"), 0o755)
	if err := syscall.Mkfifo(filepath.Join(cwd, ".agents", "mcp_config.json"), 0o644); err != nil {
		t.Skip("cannot make a FIFO here:", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := For(executor("agy")).Launch(context.Background(), Turn{Prompt: "hi", Cwd: cwd})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("agy launched over a FIFO config")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO config blocked")
	}
}
