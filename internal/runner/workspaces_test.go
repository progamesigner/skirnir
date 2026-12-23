package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestTheRunsOfOneKeyShareAWorkspaceAndOtherKeysDoNot(t *testing.T) {
	e := newEnv(t)
	e.attempt("w1", object{"prompt": "one"}, claimOptions{key: "conv:c1"})
	first := e.call()["cwd"].(string)
	os.WriteFile(filepath.Join(first, "notes.txt"), []byte("kept"), 0o644)
	e.attempt("w2", object{"prompt": "two"}, claimOptions{key: "conv:c1"})
	second := e.call()["cwd"].(string)
	e.attempt("w3", object{"prompt": "three"}, claimOptions{key: "conv:c2"})
	other := e.call()["cwd"].(string)
	same(t, [2]string{first, second}, [2]string{e.folder("conv:c1"), e.folder("conv:c1")})
	notes, _ := os.ReadFile(filepath.Join(second, "notes.txt"))
	same(t, string(notes), "kept")
	if other == first || filepath.Dir(other) != e.path("ws") {
		t.Fatal(other)
	}
}

func TestAnIsolatedWorkspaceGoesOnceItsRunEnds(t *testing.T) {
	e := newEnv(t)
	e.huginn.runStatus = "queued"
	e.attempt("w4", object{"prompt": "please fail"}, claimOptions{key: "run:r1", mode: "isolated"})
	// NOTE: the run tries again, so its next attempt finds what this one left
	if !exists(e.call()["cwd"].(string)) {
		t.Fatal("the workspace went before its run ended")
	}
	e.huginn.runStatus = ""
	e.attempt("w5", object{"prompt": "done"}, claimOptions{key: "run:r1", mode: "isolated"})
	if exists(e.call()["cwd"].(string)) {
		t.Fatal("the workspace outlived its run")
	}
}

func TestARunWithoutAConversationLeavesNoWorkspace(t *testing.T) {
	// NOTE: Huginn keys such a run by its own id, even when its session is shared
	e := newEnv(t)
	e.attempt("w6", object{"prompt": "done"}, claimOptions{key: "run:r2"})
	if exists(e.call()["cwd"].(string)) {
		t.Fatal("the workspace outlived its run")
	}
}

func TestKeysBecomeDistinctSafeDirectoryNames(t *testing.T) {
	w := NewWorkspaces(t.TempDir(), time.Hour, nil)
	names := map[string]bool{}
	for _, key := range []string{"conv:a/b", "conv:a-b", "../x", ":"} {
		name := filepath.Base(w.Path(key))
		if strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
			t.Fatal(name)
		}
		names[name] = true
	}
	same(t, len(names), 4)
}

func TestRunsOfOneKeyTakeTurns(t *testing.T) {
	w := NewWorkspaces(t.TempDir(), time.Hour, nil)
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	var group sync.WaitGroup
	for _, name := range []string{"a", "b"} {
		group.Go(func() {
			_, release, err := w.Hold(context.Background(), "conv:c")
			if err != nil {
				t.Error(err)
				return
			}
			note(name + " in")
			time.Sleep(50 * time.Millisecond)
			note(name + " out")
			release()
		})
		time.Sleep(10 * time.Millisecond)
	}
	group.Wait()
	same(t, order, []string{"a in", "a out", "b in", "b out"})
	same(t, len(w.keys), 0)
}

func TestASweepDeletesIdleWorkspacesOnly(t *testing.T) {
	root := t.TempDir()
	w := NewWorkspaces(root, time.Minute, nil)
	for _, key := range []string{"old", "fresh", "held"} {
		_, release, err := w.Hold(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	past := time.Now().Add(-2 * time.Minute)
	os.Chtimes(w.Path("old"), past, past)
	os.Chtimes(w.Path("held"), past, past)
	_, release, _ := w.Hold(context.Background(), "held")
	w.Sweep()
	release()
	entries, _ := os.ReadDir(root)
	var left []string
	for _, entry := range entries {
		if entry.Name() != ".skirnir" {
			left = append(left, entry.Name())
		}
	}
	want := []string{filepath.Base(w.Path("fresh")), filepath.Base(w.Path("held"))}
	slices.Sort(want)
	same(t, left, want)
}

func TestASweepLeavesWhatSkirnirDidNotMake(t *testing.T) {
	root := t.TempDir()
	past := time.Now().Add(-time.Hour)
	// NOTE: the second is named as a workspace would be
	theirs := []string{filepath.Join(root, "my-project"), filepath.Join(root, "app-0123456789ab")}
	for _, dir := range theirs {
		os.Mkdir(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "thesis.txt"), []byte("mine"), 0o644)
		os.Chtimes(dir, past, past)
	}
	w := NewWorkspaces(root, time.Minute, nil)
	_, release, err := w.Hold(context.Background(), "conv:c")
	if err != nil {
		t.Fatal(err)
	}
	w.Sweep()
	release()
	w.Remove("conv:c")
	w.Sweep()
	for _, dir := range theirs {
		if !exists(filepath.Join(dir, "thesis.txt")) {
			t.Fatal("a directory Skírnir did not make was deleted:", dir)
		}
	}
}
