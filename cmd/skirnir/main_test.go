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

func TestASecondSignalEndsSkirnirAtOnce(t *testing.T) {
	reported := make(chan struct{}, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/attempts" {
			deadline := time.Now().Add(time.Hour).Format(time.RFC3339)
			fmt.Fprintf(w, `{"attempt": {"id": "a", "executor": "gone", "deadline": %q}, "run": {"id": "r"}, "token": "k"}`, deadline)
			return
		}
		reported <- struct{}{}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "config.yaml")
	text := fmt.Sprintf("huginn: %s\nstate_dir: %q\nexecutors: {codex: {harness: codex}}\n", server.URL, t.TempDir())
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := skirnir(t, "-config "+path+" serve")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { defer close(ended); _ = cmd.Wait() }()
	// NOTE: Huginn takes no result, so the first signal leaves Skírnir trying again
	for range 2 {
		<-reported
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("Skírnir went on after the second signal")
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
