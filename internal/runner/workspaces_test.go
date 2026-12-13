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
		os.Mkdir(w.Path(key), 0o755)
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
		left = append(left, entry.Name())
	}
	want := []string{filepath.Base(w.Path("fresh")), filepath.Base(w.Path("held"))}
	slices.Sort(want)
	same(t, left, want)
}

func TestWaitingForInputKeepsTheWorkspaceAndResumesTheReportedSession(t *testing.T) {
	e := newEnv(t)
	options := claimOptions{key: "run:review", mode: "isolated"}
	e.huginn.runStatus = "waiting_for_input"
	first := e.attempt("wait1", object{"prompt": "ask for the title"}, options)
	session := first["output"].(object)["session"].(string)
	cwd := e.call()["cwd"].(string)
	if session == "" || !exists(cwd) {
		t.Fatal("waiting for input lost the session or workspace")
	}

	e.huginn.runStatus = ""
	answer := "[Answer to \"Title?\": December inventory]"
	second := e.attempt("wait2", object{
		"prompt": answer, "interaction_id": "question",
		"session": session, "sessions": object{"codex": session},
	}, options)
	seen := e.call()
	argv := args(seen)
	same(t, argv[len(argv)-3:], []string{"resume", session, "-"})
	same(t, seen["prompt"], answer)
	same(t, seen["cwd"], cwd)
	same(t, seen["token"], "token-wait2")
	same(t, second["status"], "succeeded")
	if exists(cwd) {
		t.Fatal("the completed run left its isolated workspace behind")
	}
}
