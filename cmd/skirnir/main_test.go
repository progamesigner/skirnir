//go:build !windows

package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv("SKIRNIR_ARGS"); ok {
		os.Args = append(os.Args[:1], strings.Fields(args)...)
		main()
		return
	}
	os.Exit(m.Run())
}

// skirnir is the program with these arguments, run as a process of its own.
func skirnir(t *testing.T, args string) *exec.Cmd {
	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append(os.Environ(), "SKIRNIR_ARGS="+args, "SKIRNIR_TOKEN=runner-key")
	return cmd
}

func TestAnArgumentAfterTheCommandIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("huginn: http://huginn.test\nexecutors: {codex: {harness: codex}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := skirnir(t, "-config "+path+" check").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	out, err := skirnir(t, "-config "+path+" check -config other.yaml").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "usage: skirnir [-config FILE]") {
		t.Fatal(err, string(out))
	}
}

func TestAClosedTerminalStopsServingGently(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("hangups are ignored here, as under nohup")
	}
	polled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case polled <- struct{}{}:
		default:
		}
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "config.yaml")
	text := fmt.Sprintf("huginn: %s\nstate_dir: %q\nclaim_wait: 1\nexecutors: {codex: {harness: codex}}\n", server.URL, t.TempDir())
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SKIRNIR_TOKEN", "runner-key")
	served := make(chan error, 1)
	go func() { served <- serve(path, slog.New(slog.DiscardHandler)) }()
	select {
	case <-polled:
	case err := <-served:
		t.Fatal("serving ended early:", err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serving went on after the hangup")
	}
}
