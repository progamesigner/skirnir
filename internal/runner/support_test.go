package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/huginn"
)

// fakes holds the fake harness, built once, under each harness's name.
var fakes string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "skirnir-fakes")
	if err != nil {
		panic(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "fake"+exe()), "./testdata/fake")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		panic(err)
	}
	for _, name := range []string{"codex", "claude", "copilot", "opencode", "agy"} {
		if err := os.Link(filepath.Join(dir, "fake"+exe()), filepath.Join(dir, name+exe())); err != nil {
			panic(err)
		}
	}
	fakes = dir
	retryPause = 0
	firstBackoff = time.Millisecond
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func exe() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

type object = map[string]any

type upload struct {
	Name, MIME string
	Data       string
}

// fakeHuginn answers as Huginn would, and remembers what it was told.
type fakeHuginn struct {
	mu     sync.Mutex
	claims []object
	// Renewals from which on the run counts as cancelled; 0 never.
	cancelAfter int
	// Asked on every renewal; the run counts as cancelled once it answers true.
	cancelWhen           func() bool
	lost                 bool
	renewals             int
	refused              []string
	results              map[string]object
	reports              []object
	resultFault          func(http.ResponseWriter, int) bool
	dropFirstResultReply bool
	expect               int
	reported             chan struct{}
	// What becomes of the run; empty ends it with the attempt's status.
	runStatus string
	blobs     map[string]string
	uploads   []upload
	// Input files answered 502 before one is sent.
	refuseFetches int
	// Uploads answered 500 before one is taken.
	refuseUploads       int
	events              map[string][]object
	dropFirstEventReply bool
	eventSeqs           []int
	// Handed out on every renewal until the runner lists them as consumed.
	steers   []object
	consumed []string
	// Results with an output are refused, as Huginn refuses one it cannot store.
	refuseOutputs bool
	// So is the reason session_lost, as by a Huginn from before it.
	refuseLost bool
	// Results with an output are answered 500 every time.
	breakOutputs bool
	// So are those whose error quotes the answer.
	breakAnswers bool
	// When each result came in.
	tried []time.Time
	// Renewals answered with something that is not a lease, as a broken proxy would.
	garbled int
	// Requests whose path ends so wait long for their answer; set before the first one.
	stuck string
	asked [][]string
}

func (f *fakeHuginn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if f.stuck != "" && strings.HasSuffix(r.URL.Path, f.stuck) {
		select {
		case <-time.After(8 * time.Second):
		case <-r.Context().Done():
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	var sent object
	_ = json.Unmarshal(body, &sent)
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/huginn")
	if path == "/v1/attempts" {
		if r.Header.Get("Authorization") != "Bearer runner-key" {
			answer(401, object{"error": "UNAUTHORIZED"})
			return
		}
		var executors []string
		for _, e := range sent["executors"].([]any) {
			executors = append(executors, e.(string))
		}
		f.asked = append(f.asked, executors)
		if len(f.claims) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		claim := f.claims[0]
		f.claims = f.claims[1:]
		answer(201, claim)
		return
	}
	attempt := strings.Split(path, "/")[3]
	if r.Header.Get("Authorization") != "Bearer token-"+attempt {
		answer(401, object{"error": "UNAUTHORIZED"})
		return
	}
	if f.lost {
		f.refused = append(f.refused, path)
		answer(409, object{"error": "lost"})
		return
	}
	switch {
	case strings.HasSuffix(path, "/events"):
		held := f.events[attempt]
		last := 0.0
		if len(held) > 0 {
			last = held[len(held)-1]["seq"].(float64)
		}
		for _, e := range sent["events"].([]any) {
			event := e.(object)
			seq := event["seq"].(float64)
			f.eventSeqs = append(f.eventSeqs, int(seq))
			if seq > last {
				held = append(held, event)
			}
		}
		f.events[attempt] = held
		if f.dropFirstEventReply {
			f.dropFirstEventReply = false
			panic(http.ErrAbortHandler)
		}
		accepted := 0.0
		if len(held) > 0 {
			accepted = held[len(held)-1]["seq"].(float64)
		}
		answer(200, object{"accepted": accepted})
	case strings.Contains(path, "/blobs"):
		f.blob(w, r, body, answer)
	case strings.HasSuffix(path, "/lease"):
		for _, id := range sent["consumed"].([]any) {
			f.consumed = append(f.consumed, id.(string))
		}
		f.renewals++
		if f.garbled > 0 {
			f.garbled--
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, "<html>gateway</html>")
			return
		}
		steers := []object{}
		for _, steer := range f.steers {
			if !slices.Contains(f.consumed, steer["id"].(string)) {
				steers = append(steers, steer)
			}
		}
		answer(200, object{
			"lease_until": time.Now().Add(90 * time.Second).Format(time.RFC3339Nano),
			"cancelled":   f.cancelAfter > 0 && f.renewals >= f.cancelAfter || f.cancelWhen != nil && f.cancelWhen(),
			"steers":      steers,
		})
	default:
		f.tried = append(f.tried, time.Now())
		f.reports = append(f.reports, sent)
		if f.resultFault != nil && f.resultFault(w, len(f.reports)) {
			return
		}
		error, _ := sent["error"].(string)
		if _, output := sent["output"]; (f.refuseOutputs && output) || (f.refuseLost && sent["reason"] == "session_lost") || len([]rune(error)) > 4000 {
			answer(422, object{"error": "VALIDATION_ERROR"})
			return
		}
		if _, output := sent["output"]; f.breakOutputs && output || f.breakAnswers && strings.Contains(error, "The answer began: ") {
			answer(500, object{"error": "INTERNAL"})
			return
		}
		if previous, ok := f.results[attempt]; ok {
			if previous["status"] != sent["status"] {
				answer(409, object{"error": "already ended"})
				return
			}
		} else {
			f.results[attempt] = sent
			if len(f.results) == f.expect {
				close(f.reported)
			}
			if f.dropFirstResultReply {
				f.dropFirstResultReply = false
				interruptReply(w, http.StatusOK)
			}
		}
		run := f.runStatus
		if run == "" {
			run = sent["status"].(string)
		}
		answer(200, object{"attempt": sent["status"], "run": run})
	}
}

func interruptReply(w http.ResponseWriter, status int) {
	w.WriteHeader(status)
	io.WriteString(w, "{")
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func (f *fakeHuginn) blob(w http.ResponseWriter, r *http.Request, body []byte, answer func(int, any)) {
	if r.Method == http.MethodGet {
		blob := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		data, ok := f.blobs[blob]
		switch {
		case f.refuseFetches > 0:
			f.refuseFetches--
			answer(502, object{"error": "try later"})
		case strings.HasPrefix(blob, "gone"):
			answer(404, object{"error": "RUN_BLOB_NOT_FOUND"})
		case !ok:
			answer(403, object{"error": "forbidden"})
		default:
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, data)
		}
		return
	}
	if f.refuseUploads > 0 {
		f.refuseUploads--
		answer(500, object{"error": "try later"})
		return
	}
	f.uploads = append(f.uploads, upload{r.Header.Get("X-Filename"), r.Header.Get("Content-Type"), string(body)})
	answer(201, object{"blob": fmt.Sprintf("b%d", len(f.uploads))})
}

// env is one test's world: its directory, its Huginn and a runner's config for both.
type env struct {
	t      *testing.T
	dir    string
	huginn *fakeHuginn
	server *httptest.Server
	// Executor settings the next attempt runs with.
	keep []string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	// NOTE: resolved, as macOS's temporary directory is behind a link the harness sees through
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	// NOTE: the fakes record what they saw here, wherever the run's workspace is
	t.Setenv("FAKE_RECORD", filepath.Join(dir, "work"))
	f := &fakeHuginn{results: map[string]object{}, events: map[string][]object{}, reported: make(chan struct{}), blobs: map[string]string{}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return &env{t: t, dir: dir, huginn: f, server: server}
}

func (e *env) path(parts ...string) string {
	return filepath.Join(append([]string{e.dir}, parts...)...)
}

// config is the runner's config for this test, with YAML lines changed or added.
func (e *env) config(lines ...string) *config.Config {
	e.t.Helper()
	keep, _ := json.Marshal(e.keep)
	if e.keep == nil {
		keep = []byte("[]")
	}
	command := func(name string) string { return quote(filepath.Join(fakes, name+exe())) }
	text := fmt.Sprintf(`huginn: %s/huginn/
state_dir: %s
workspaces: %s
renew_every: 0.05
pass_env: [FAKE_RECORD]
executors:
  codex: {harness: codex, command: %s, home: %s, args: [--sandbox, workspace-write], keep_mcp_servers: %s}
  claude: {harness: claude, command: %s, home: %s, args: [--permission-mode, acceptEdits]}
  copilot: {harness: copilot, command: %s, home: %s, args: [--allow-all-tools], keep_mcp_servers: %s}
  opencode: {harness: opencode, command: %s, args: [--auto], keep_mcp_servers: %s}
  agy: {harness: agy, command: %s, args: [--dangerously-skip-permissions], keep_mcp_servers: %s}
`, e.server.URL, quote(e.path("state")), quote(e.path("ws")),
		command("codex"), quote(e.path("codex-home")), keep,
		command("claude"), quote(e.path("claude-home")),
		command("copilot"), quote(e.path("copilot-home")), keep,
		command("opencode"), keep, command("agy"), keep)
	text += strings.Join(lines, "\n")
	c, err := config.Parse([]byte(text))
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func quote(s string) string { data, _ := json.Marshal(s); return string(data) }

func (e *env) runner(lines ...string) *Runner {
	log := slog.New(slog.NewTextHandler(testWriter{e.t}, nil))
	return New(e.config(lines...), huginn.New(e.config().BaseURL(), "runner-key"), nil, log)
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

type claimOptions struct {
	executor string
	seconds  float64
	key      string
	mode     string
	inputs   []object
}

func claimFor(id string, payload object, o claimOptions) object {
	if o.executor == "" {
		o.executor = "codex"
	}
	if o.seconds == 0 {
		o.seconds = 60
	}
	if o.key == "" {
		o.key = "run:run-" + id
	}
	if o.mode == "" {
		o.mode = "shared"
	}
	if o.inputs == nil {
		o.inputs = []object{}
	}
	deadline := time.Now().Add(time.Duration(o.seconds * float64(time.Second)))
	return object{
		"attempt": object{"id": id, "number": 1, "executor": o.executor, "deadline": deadline.Format(time.RFC3339Nano), "extra": "ignored"},
		"run": object{
			"id": "run-" + id, "kind": "turn", "payload": payload,
			"workspace_key": o.key, "session_mode": o.mode, "inputs": o.inputs,
		},
		"token": "token-" + id,
	}
}

func decode[T any](t *testing.T, value any) *T {
	t.Helper()
	data, _ := json.Marshal(value)
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

// attempt runs one claimed attempt to its end and answers what it reported to Huginn.
func (e *env) attempt(id string, payload object, o claimOptions) object {
	e.t.Helper()
	e.runner().Attempt(context.Background(), decode[huginn.Claim](e.t, claimFor(id, payload, o)))
	e.huginn.mu.Lock()
	defer e.huginn.mu.Unlock()
	if result, ok := e.huginn.results[id]; ok {
		return result
	}
	return object{}
}

// printed says whether the attempt's harness has printed the text yet.
func (e *env) printed(attempt, text string) func() bool {
	return func() bool {
		log, _ := os.ReadFile(e.path("state", "attempts", attempt+".jsonl"))
		return strings.Contains(string(log), text)
	}
}

// call is what the fake harness last saw: its arguments, prompt and environment.
func (e *env) call() object {
	e.t.Helper()
	data, err := os.ReadFile(e.path("work", "call.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	var seen object
	if err := json.Unmarshal(data, &seen); err != nil {
		e.t.Fatal(err)
	}
	return seen
}

func (e *env) called() bool {
	_, err := os.Stat(e.path("work", "call.json"))
	return err == nil
}

func (e *env) write(name string, value any) {
	e.t.Helper()
	data, _ := json.Marshal(value)
	if err := os.WriteFile(e.path("work", name), data, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func args(seen object) []string {
	var out []string
	for _, a := range seen["args"].([]any) {
		out = append(out, a.(string))
	}
	return out
}

// same fails the test unless got and want encode to the same JSON.
func same(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	var gv, wv any
	_ = json.Unmarshal(g, &gv)
	_ = json.Unmarshal(w, &wv)
	gj, _ := json.Marshal(gv)
	wj, _ := json.Marshal(wv)
	if string(gj) != string(wj) {
		t.Fatalf("\n got: %s\nwant: %s", gj, wj)
	}
}
