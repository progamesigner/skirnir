// Package harness runs one turn of an agent CLI and reads what it printed.
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/proc"
)

// JobCredentialEnv is the attempt token's variable; the harness points the worker MCP at it.
const JobCredentialEnv = "HUGINN_JOB_TOKEN"

// ListTimeout bounds a harness's own listing commands, such as `mcp list`.
var ListTimeout = 30 * time.Second

// LongestRest is the longest Huginn rests an executor.
const LongestRest = 7 * 86400

// What a harness needs from the runner's environment; the rest stays behind.
var passed = []string{
	"HOME", "LANG", "LANGUAGE", "LOGNAME", "PATH", "SHELL", "TERM", "TMPDIR", "TZ", "USER",
	"SSL_CERT_DIR", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE",
	"ALL_PROXY", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
	"all_proxy", "http_proxy", "https_proxy", "no_proxy",
	// NOTE: Windows finds programs, its profile and its temporary files through these
	"APPDATA", "COMSPEC", "LOCALAPPDATA", "PATHEXT", "PROGRAMDATA", "PROGRAMFILES",
	"SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "TMP", "USERNAME", "USERPROFILE", "WINDIR",
}

var passedPrefixes = []string{"LC_", "XDG_"}

// Error says the harness cannot run this job, and why.
type Error struct {
	Message string
	// The harness had not started, so trying the run again repeats nothing.
	Retry bool
	// The harness knows no session of the id it was to continue.
	SessionLost bool
}

func (e *Error) Error() string { return e.Message }

func fail(format string, args ...any) error { return &Error{Message: fmt.Sprintf(format, args...)} }

// Turn is one job as the harness runs it.
type Turn struct {
	Prompt string
	// A session the harness reported earlier, to continue; empty opens a new one.
	Session   string
	WorkerMCP string
	Token     string
	// The run's workspace; the harness runs in it.
	Cwd string
	// More variables the runner's config passes on, e.g. GH_TOKEN.
	Passed []string
	// Who the harness runs as; nil runs it as the runner.
	As *proc.User
}

// Event is a run event for Huginn: `delta`, `progress`, `tool` and the like.
type Event struct {
	Name string
	Data map[string]any
}

type Outcome struct {
	Session string
	Text    string
	// The text of the last turn the harness said it finished; it may stay for background work.
	Answer *string
	// It left work open with that answer, or has begun another turn since.
	Unfinished bool
	// It has not said that its turn finished, which a harness that exits well does.
	Incomplete bool
	// Set only when the turn itself failed; errors alone may precede a success.
	Failure   string
	LastError string
	// The last line of text before the session opened, or the last that tells of an error.
	Printed string
	// The harness knows no session of the id it was to continue, so it did nothing.
	SessionLost bool
	// The account ran out of quota; Huginn rests the executor until it is back.
	RateLimited bool
	// Seconds until the quota is back, when the harness says.
	RetryAfter *int
}

// lost notes that the harness refused to continue its session, in its own words.
func (o *Outcome) lost(why string) {
	o.SessionLost, o.Failure = true, strings.TrimSpace(why)
}

// answered notes that the harness said its turn finished, with the text so far.
func (o *Outcome) answered() {
	text := o.Text
	o.Answer = &text
}

type Launch struct {
	Argv []string
	Env  []string
}

type Harness interface {
	// Launch answers the command that runs the turn, and its environment.
	Launch(ctx context.Context, turn Turn) (Launch, error)
	// Listens says whether the turn is a conversation that needs what the harness prints.
	Listens() bool
	// Converse hands the turn to the running harness; one that listens reads inbox.
	Converse(ctx context.Context, stdin io.Writer, turn Turn, inbox <-chan string) error
	// Line folds one printed line into the outcome and answers the events it tells of.
	Line(line string) []Event
	// Outcome is what the lines so far say of the turn.
	Outcome() Outcome
}

// For answers a harness for one turn of the executor; each turn gets its own.
func For(e config.Executor) Harness {
	b := base{executor: e, tools: map[string]string{}}
	switch e.Harness {
	case "codex":
		return &Codex{b}
	case "claude":
		return &Claude{base: b}
	case "copilot":
		return &Copilot{b}
	case "opencode":
		return &Opencode{base: b}
	default:
		return &Agy{base: b}
	}
}

type base struct {
	executor config.Executor
	// The name of each tool call under way, for harnesses that end one by its id.
	tools   map[string]string
	outcome Outcome
}

func (b *base) Outcome() Outcome {
	outcome := b.outcome
	// NOTE: copilot does not document that every turn that finished says so
	switch b.executor.Harness {
	case "codex", "claude":
		outcome.Incomplete = outcome.Answer == nil
	case "opencode":
		outcome.Incomplete = outcome.Text == "" && outcome.LastError != ""
	}
	return outcome
}

// print keeps text from before the session; codex follows an error with its usage.
func (b *base) print(line string) {
	line = strings.TrimSpace(strings.ToValidUTF8(line[:min(len(line), 500)], ""))
	isError := func(s string) bool { return strings.HasPrefix(strings.ToLower(s), "error") }
	if b.outcome.Session == "" && line != "" && (isError(line) || !isError(b.outcome.Printed)) {
		b.outcome.Printed = line
	}
}

func (b *base) Listens() bool { return false }

func (b *base) Converse(_ context.Context, stdin io.Writer, turn Turn, _ <-chan string) error {
	_, err := io.WriteString(stdin, turn.Prompt)
	return err
}

// env is what the harness may see of the runner's environment, with the token and account.
func (b *base) env(turn Turn) map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		if slices.Contains(turn.Passed, name) || allowed(name, turn.As != nil) {
			env[name] = value
		}
	}
	if turn.As != nil {
		env["HOME"], env["USER"], env["LOGNAME"] = turn.As.Home, turn.As.Name, turn.As.Name
	}
	env[JobCredentialEnv] = turn.Token
	if home, variable := b.executor.HomePath(env["HOME"]), b.executor.Kind().HomeEnv; home != "" && variable != "" {
		env[variable] = home
	}
	return env
}

func allowed(name string, other bool) bool {
	// NOTE: another user's home and runtime directories are not the runner's
	if other && (name == "HOME" || name == "USER" || name == "LOGNAME" || strings.HasPrefix(name, "XDG_")) {
		return false
	}
	if slices.Contains(passed, name) || slices.Contains(passed, strings.ToUpper(name)) {
		return true
	}
	for _, prefix := range passedPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func environ(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for name, value := range env {
		out = append(out, name+"="+value)
	}
	slices.Sort(out)
	return out
}

// listJSON runs one of the harness's own listing commands where the turn runs.
func (b *base) listJSON(ctx context.Context, turn Turn, env map[string]string, args ...string) (any, error) {
	what := strings.Join(append([]string{b.executor.Harness}, args...), " ")
	ctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	// NOTE: not CommandContext, which kills only the harness; the timeout kills its group
	cmd := exec.Command(b.executor.Command, args...) //nolint:noctx
	cmd.Dir, cmd.Env = turn.Cwd, environ(env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// NOTE: a child that left the group may keep the pipes open after the group is gone
	cmd.WaitDelay = ListTimeout
	proc.Prepare(cmd, turn.As)
	group, err := proc.Start(cmd)
	if err != nil {
		return nil, fail("%s cannot start: %v", what, err)
	}
	defer group.Close()
	var waited error
	done := make(chan struct{})
	go func() { waited = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		group.Kill()
		<-done
		return nil, &Error{Message: what + " timed out", Retry: true}
	}
	err = waited
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 500 {
			detail = detail[len(detail)-500:]
		}
		return nil, fail("%s exited with %d: %s", what, cmd.ProcessState.ExitCode(), detail)
	}
	var listed any
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		return nil, fail("%s printed no JSON: %v", what, err)
	}
	return listed, nil
}

var (
	limited = regexp.MustCompile(`(?i)rate.?limit|usage.?limit|hit your limit|quota|too many requests|\b429\b|resource.?exhausted`)
	retryIn = regexp.MustCompile(`(?i)try again in (\d+(?:\.\d+)?)\s*(seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h|days?|d)\b`)
	units   = map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
)

// RateLimit says whether an error tells of a spent quota, and for how long.
func RateLimit(text string) (bool, *int) {
	// NOTE: a full disk says nothing of the account's quota
	if !limited.MatchString(strings.ReplaceAll(strings.ToLower(text), "disk quota", "")) {
		return false, nil
	}
	found := retryIn.FindStringSubmatch(text)
	if found == nil {
		return true, nil
	}
	amount, _ := strconv.ParseFloat(found[1], 64)
	seconds := Rest(amount * units[strings.ToLower(found[2])[0]])
	return true, &seconds
}

// Rest is the seconds to rest, as Huginn takes them.
func Rest(seconds float64) int {
	return int(min(max(math.RoundToEven(seconds), 0), LongestRest))
}

func said(text string) []Event {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return []Event{{"progress", map[string]any{"text": text}}}
}

// tool tells of a tool the agent called: `started`, `finished` or `failed`.
func tool(name, phase string) []Event {
	if name == "" {
		name = "tool"
	}
	return []Event{{"tool", map[string]any{"name": name, "phase": phase}}}
}

// parse answers the JSON object on one line, if it holds one.
func parse(line string) map[string]any {
	var found any
	if json.Unmarshal([]byte(line), &found) != nil {
		return nil
	}
	object, _ := found.(map[string]any)
	return object
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }

func list(v any) []any { l, _ := v.([]any); return l }

// text renders a value as Python's str(value or fallback) would, for messages.
func text(v any, fallback string) string {
	switch value := v.(type) {
	case nil:
		return fallback
	case string:
		if value == "" {
			return fallback
		}
		return value
	case bool:
		if !value {
			return fallback
		}
		return "True"
	case float64:
		if value == 0 {
			return fallback
		}
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return fallback
		}
		return string(data)
	}
}

func str(v any) (string, bool) { s, ok := v.(string); return s, ok }
