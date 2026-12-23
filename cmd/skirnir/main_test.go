//go:build !windows

package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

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
