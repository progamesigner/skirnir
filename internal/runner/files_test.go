package runner

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/huginn"
)

// tree lists what is under the folder's part, by paths relative to it.
func tree(t *testing.T, folder, part string) []string {
	t.Helper()
	root := filepath.Join(folder, part)
	found := []string{}
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != root {
			relative, _ := filepath.Rel(root, path)
			found = append(found, filepath.ToSlash(relative))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	return found
}

func input(blob, kind string, size int, name any) object {
	in := object{"blob": blob, "mime": kind, "size": size}
	if name != nil {
		in["name"] = name
	}
	return in
}

func TestInputFilesReachTheHarnessBySafeDistinctNames(t *testing.T) {
	e := newEnv(t)
	e.huginn.blobs = map[string]string{"b1": "one", "b2": "two", "b3": "three", "b4": "four"}
	inputs := []object{
		input("b1", "text/plain", 3, "note.txt"), input("b2", "text/plain", 3, "note.txt"),
		input("b3", "text/plain", 5, "../../.env"), input("b4", "image/png", 4, nil),
	}
	// NOTE: a conversation's key, so the workspace outlives the run for the checks below
	result := e.attempt("f1", object{"prompt": "read"}, claimOptions{inputs: inputs, key: "conv:f1"})
	var files map[string]string
	_ = json.Unmarshal([]byte(result["output"].(object)["text"].(string)), &files)
	same(t, files, map[string]string{"env": "three", "input-4.png": "four", "note-2.txt": "two", "note.txt": "one"})
	seen := e.call()
	if info, err := os.Stat(filepath.Join(seen["cwd"].(string), "outbox")); err != nil || !info.IsDir() {
		t.Fatal("no outbox for the harness")
	}
	want := "The files for this run are in inputs/ in the working directory: " +
		"note.txt (text/plain, 3 bytes), note-2.txt (text/plain, 3 bytes), " +
		"env (text/plain, 5 bytes), input-4.png (image/png, 4 bytes).\n\n"
	if !strings.HasPrefix(seen["prompt"].(string), want) {
		t.Fatal(seen["prompt"])
	}
}

func TestAnInputThatCannotBeFetchedFailsTheRun(t *testing.T) {
	for blob, reason := range map[string]string{"gone": "a.txt is no longer in Huginn", "other": "fetching a.txt failed: 403"} {
		e := newEnv(t)
		result := e.attempt("f2", object{"prompt": "read"}, claimOptions{inputs: []object{input(blob, "text/plain", 1, "a.txt")}})
		same(t, result["status"], "failed")
		if !strings.HasPrefix(result["error"].(string), reason) {
			t.Fatal(result["error"])
		}
		if _, again := result["retry_after"]; again {
			t.Fatal("the run is tried again, though the file will not come")
		}
	}
}

func TestAnInputIsFetchedAgainWhileHuginnMayStillSendIt(t *testing.T) {
	inputs := claimOptions{inputs: []object{input("b1", "text/plain", 3, "a.txt")}}
	e := newEnv(t)
	e.huginn.blobs = map[string]string{"b1": "one"}
	e.huginn.refuseFetches = tries - 1
	result := e.attempt("f8", object{"prompt": "read"}, inputs)
	same(t, result["status"], "succeeded")
	same(t, result["output"].(object)["text"], `{"a.txt":"one"}`)

	// NOTE: no harness ran, so Huginn may offer the run to a runner again
	e = newEnv(t)
	e.huginn.refuseFetches = tries
	result = e.attempt("f9", object{"prompt": "read"}, inputs)
	same(t, [2]any{result["status"], result["retry_after"]}, [2]any{"failed", 0})
	if e.called() {
		t.Fatal("a harness ran without its input")
	}
}

func TestAHangingInputDownloadEndsWithTheAttemptOrItsLimit(t *testing.T) {
	defer func(l time.Duration) { fetchLimit = l }(fetchLimit)
	stopping := make(chan struct{})
	close(stopping)
	for name, c := range map[string]struct {
		stopping    chan struct{}
		cancelAfter int
		seconds     float64
		limit       time.Duration
		error       string
		again       bool
	}{
		"Skírnir stops":  {stopping: stopping, error: ShuttingDown, again: true},
		"Huginn cancels": {cancelAfter: 2, error: "cancelled in Huginn"},
		"out of time":    {seconds: 2, error: PastDeadline},
		"over the limit": {limit: 300 * time.Millisecond, error: "fetching the run's files took too long", again: true},
	} {
		e := newEnv(t)
		e.huginn.stuck, e.huginn.cancelAfter = "/blobs/b1", c.cancelAfter
		if fetchLimit = time.Minute; c.limit > 0 {
			fetchLimit = c.limit
		}
		r := e.runner()
		r.stopping = c.stopping
		inputs := claimOptions{seconds: c.seconds, inputs: []object{input("b1", "text/plain", 3, "a.txt"), input("b1", "text/plain", 3, "b.txt")}}
		started := time.Now()
		r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("f13", object{"prompt": "read"}, inputs)))
		if took := time.Since(started); took > 4*time.Second {
			t.Errorf("%s: the download went on for %s", name, took)
		}
		want := object{"status": "failed", "error": c.error}
		if c.again {
			want["retry_after"] = 0
		}
		same(t, e.huginn.results["f13"], want)
		if e.called() {
			t.Errorf("%s: a harness ran without its input", name)
		}
	}
}

func TestTheOutboxIsDeliveredAndEmptied(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("f3", object{"prompt": "make"}, claimOptions{key: "conv:c1"})["status"], "succeeded")
	uploads := e.huginn.uploads
	slices.SortFunc(uploads, func(a, b upload) int { return strings.Compare(a.Name, b.Name) })
	same(t, uploads, []upload{
		{"%E5%A0%B1%E5%91%8A.md", "text/markdown", "# done"},
		{"a.png", "image/png", "png"},
	})
	same(t, tree(t, e.folder("conv:c1"), "outbox"), []string{"charts"})
}

func TestFilesHuginnWillNotTakeAreSetAside(t *testing.T) {
	e := newEnv(t)
	defer func(l int64) { largest = l }(largest)
	largest = 5
	e.huginn.refuseUploads = tries
	saysNotDelivered(t, e.attempt("f4", object{"prompt": "make"}, claimOptions{key: "conv:c2"}), "charts/a.png, 報告.md")
	same(t, len(e.huginn.uploads), 0)
	same(t, tree(t, e.folder("conv:c2"), "undelivered"), []string{"charts", "charts/a.png", "報告.md"})
}

func TestWhatHuginnTakesTooLongDoesNotHoldUpTheResult(t *testing.T) {
	for stuck, left := range map[string][]string{"/blobs": {"charts", "charts/a.png", "報告.md"}, "/events": {"charts", "charts/a.png", "報告.md"}} {
		e := newEnv(t)
		e.huginn.stuck = stuck
		started := time.Now()
		result := e.attempt("f12", object{"prompt": "make"}, claimOptions{key: "conv:c4", seconds: 4})
		if took := time.Since(started); took > 7*time.Second {
			t.Fatalf("%s: the result came after %s, past the attempt's deadline", stuck, took)
		}
		saysNotDelivered(t, result, "charts/a.png, 報告.md")
		// NOTE: the conversation's next turn delivers them
		same(t, tree(t, e.folder("conv:c4"), "outbox"), left)
	}
}

func TestAnAnswerDoesNotWaitLongForWhatHuginnDoesNotTake(t *testing.T) {
	defer func(p, d time.Duration) { progressLimit, deliverLimit = p, d }(progressLimit, deliverLimit)
	progressLimit, deliverLimit = 300*time.Millisecond, 300*time.Millisecond
	for _, stuck := range []string{"/blobs", "/events"} {
		e := newEnv(t)
		e.huginn.stuck = stuck
		started := time.Now()
		same(t, e.attempt("f14", object{"prompt": "make"}, none)["status"], "succeeded")
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s: the answer came after %s", stuck, took)
		}
		if stuck == "/blobs" {
			// NOTE: no later turn delivers them, so they stay for the owner to find
			same(t, tree(t, e.folder("run:run-f14"), "outbox"), []string{"charts", "charts/a.png", "報告.md"})
		}
	}
}

// saysNotDelivered checks that the answer is there and ends by naming the files.
func saysNotDelivered(t *testing.T, result object, files string) {
	t.Helper()
	same(t, result["status"], "succeeded")
	text := result["output"].(object)["text"].(string)
	if !strings.HasPrefix(text, "answer to ") || !strings.HasSuffix(text, "\n\nThese files were not delivered: "+files+".") {
		t.Fatal(text)
	}
}

func TestOnlyTheFirstOfManyUndeliveredFilesAreNamed(t *testing.T) {
	names := strings.Split("abcdefghijkl", "")
	same(t, notDelivered(names[:1]), "These files were not delivered: a.")
	same(t, notDelivered(names[:10]), "These files were not delivered: a, b, c, d, e, f, g, h, i, j.")
	same(t, notDelivered(names), "These files were not delivered: a, b, c, d, e, f, g, h, i, j and 2 more.")
}

func TestALinkInTheOutboxIsNeverFollowed(t *testing.T) {
	e := newEnv(t)
	secret := e.path("secret.txt")
	os.WriteFile(secret, []byte("the runner's"), 0o600)
	folder := e.folder("conv:link")
	os.MkdirAll(filepath.Join(folder, "outbox"), 0o755)
	if err := os.Symlink(secret, filepath.Join(folder, "outbox", "leak.txt")); err != nil {
		t.Skip("cannot make a link here:", err)
	}
	// NOTE: a link to a directory outside must not take the inbox there either
	if err := os.Symlink(e.path("work"), filepath.Join(folder, "inputs")); err != nil {
		t.Fatal(err)
	}
	e.huginn.blobs = map[string]string{"b1": "one"}
	result := e.attempt("f6", object{"prompt": "hi"}, claimOptions{key: "conv:link", inputs: []object{input("b1", "text/plain", 3, "x.txt")}})
	same(t, result["status"], "failed")
	same(t, len(e.huginn.uploads), 0)
	if _, err := os.Stat(e.path("work", "x.txt")); err == nil {
		t.Fatal("an input was written outside the workspace")
	}
}

func TestInputNamesAreOnesEveryOSTakes(t *testing.T) {
	long := strings.Repeat("長", 100) + ".pdf"
	for name, want := range map[string]string{
		"notes 10:30.txt": "notes 10_30.txt",
		`a<b>"c|d?e*.md`:  "a_b__c_d_e_.md",
		"CON":             "_CON",
		"nul.txt":         "_nul.txt",
		"console.txt":     "console.txt",
		"tail. ":          "tail",
		"bell\a\x07.txt":  "bell__.txt",
		"bad\xff.txt":     "bad_.txt",
		"..":              "input-1.txt",
		long:              strings.Repeat("長", 65) + ".pdf",
	} {
		got := inboxName(&name, "input-1.txt", nil)
		if got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}

func TestInputNamesDifferInMoreThanCase(t *testing.T) {
	// NOTE: macOS and Windows take these two for one file
	name := "report.pdf"
	same(t, inboxName(&name, "input-2.pdf", []string{"Report.pdf"}), "report-2.pdf")
	same(t, inboxName(&name, "input-3.pdf", []string{"Report.pdf", "REPORT-2.PDF"}), "report-3.pdf")
}

func TestAnInputReplacesWhatARunLeftInItsPlace(t *testing.T) {
	e := newEnv(t)
	victim := e.path("victim.txt")
	os.WriteFile(victim, []byte("keep me"), 0o644)
	folder := e.folder("conv:hard")
	os.MkdirAll(filepath.Join(folder, "inputs"), 0o755)
	if err := os.Link(victim, filepath.Join(folder, "inputs", "x.txt")); err != nil {
		t.Skip("cannot make a hard link here:", err)
	}
	e.huginn.blobs = map[string]string{"b1": "one"}
	result := e.attempt("f7", object{"prompt": "read"}, claimOptions{key: "conv:hard", inputs: []object{input("b1", "text/plain", 3, "x.txt")}})
	same(t, result["status"], "succeeded")
	data, _ := os.ReadFile(victim)
	same(t, string(data), "keep me")
	data, _ = os.ReadFile(filepath.Join(folder, "inputs", "x.txt"))
	same(t, string(data), "one")
}
