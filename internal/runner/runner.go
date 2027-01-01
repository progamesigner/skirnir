// Package runner claims attempts from Huginn, runs them with their harness and reports them.
package runner

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/harness"
	"github.com/progamesigner/skirnir/internal/huginn"
	"github.com/progamesigner/skirnir/internal/proc"
)

const (
	// ShuttingDown says why a harness stops when Skírnir is told to; Huginn may try again.
	ShuttingDown = "Skírnir is shutting down"
	// PastDeadline says a harness stops because its attempt has no time left.
	PastDeadline = "the attempt reached its deadline"
	// OutOfTouch says a harness stops before another attempt may begin the run again.
	OutOfTouch = "Skírnir lost touch with Huginn"
	// Huginn begins a run again in a new session for this reason, if the attempt sent nothing.
	sessionLost = "session_lost"
	// Huginn's limit for a result's error, in characters.
	errorLimit = 4000
	// How much of an error goes into the sentence that says work was cut off.
	whyLimit = 200
	// How much of an error printed before the session is reported, in characters.
	printedLimit = 500
	// How much of an answer Huginn cannot take goes into the error.
	answerLimit = 1000
	reportTries = 8
	lastBackoff = time.Minute
)

var (
	firstBackoff = time.Second
	// How long a stopped harness gets to exit before it is killed.
	Grace = 10 * time.Second
	// Huginn times an attempt out at its deadline; stop early enough to still report.
	Margin = Grace + 15*time.Second
	// How long after its last renewal a harness may run: Huginn's 90 seconds, less its stop.
	leaseLimit = 90*time.Second - Grace - 5*time.Second
	// How long a finished answer waits for the last progress, and then for its files.
	progressLimit = 5 * time.Second
	deliverLimit  = 2 * time.Minute

	// Session ids as harnesses make them; nothing a shell or an option parser reads.
	sessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,199}$`)
)

type Runner struct {
	config *config.Config
	client *huginn.Client
	log    *slog.Logger
	spaces *Workspaces
	owner  *proc.User
	// Closed once Skírnir is told to stop: no harness starts and those running stop.
	stopping <-chan struct{}
}

// New answers a runner; owner, when set, is who the harnesses run as.
func New(c *config.Config, client *huginn.Client, owner *proc.User, log *slog.Logger) *Runner {
	return &Runner{
		config: c,
		client: client,
		log:    log,
		owner:  owner,
		spaces: NewWorkspaces(c.WorkspacesPath(), c.WorkspaceIdle(), owner),
	}
}

// Serve claims and runs attempts until ctx ends, then stops those running and reports them.
func (r *Runner) Serve(ctx context.Context) {
	r.stopping = ctx.Done()
	executors := make([]string, 0, len(r.config.Executors))
	for name := range r.config.Executors {
		executors = append(executors, name)
	}
	slots := make(chan struct{}, r.config.Concurrency)
	var running sync.WaitGroup
	delay := firstBackoff
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			continue
		}
		claim, err := r.client.Claim(ctx, executors, r.config.ClaimWait)
		if err != nil || claim == nil {
			<-slots
			if err != nil && ctx.Err() == nil {
				r.log.Warn("claiming failed", "retry_in", delay, "error", err)
				pause(ctx, delay)
				delay = min(delay*2, lastBackoff)
			}
			continue
		}
		delay = firstBackoff
		running.Go(func() {
			defer func() { <-slots }()
			r.Attempt(context.WithoutCancel(ctx), claim)
		})
	}
	running.Wait()
}

// held is one claimed attempt, from the claim until its result is reported.
type held struct {
	claim    *huginn.Claim
	steering *steering
	claimed  time.Time
	log      *slog.Logger
	// Closed with why the attempt must stop, e.g. once Huginn cancels the run.
	ending  chan struct{}
	why     string
	endOnce sync.Once
	// Ends the attempt's context, with ErrLost as the cause once the lease is lost.
	cancel   context.CancelCauseFunc
	reported atomic.Bool
}

func (h *held) end(why string) {
	h.endOnce.Do(func() { h.why = why; close(h.ending) })
}

// Attempt carries out the attempt and reports its result, keeping its lease all along.
func (r *Runner) Attempt(ctx context.Context, claim *huginn.Claim) {
	h := &held{
		claim:    claim,
		steering: newSteering(r.client, claim),
		claimed:  time.Now(),
		log:      r.log.With("attempt", claim.Attempt.ID),
		ending:   make(chan struct{}),
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	h.cancel = cancel
	kept := make(chan struct{})
	go func() { defer close(kept); r.keep(ctx, h, cancel) }()
	defer func() { cancel(nil); <-kept }()
	defer func() {
		// NOTE: whatever went wrong, Huginn hears of it now, not when the lease lapses
		if failure := recover(); failure != nil {
			h.log.Error("the attempt crashed", "panic", failure)
			if !h.reported.Load() {
				r.report(ctx, h, huginn.Result{Status: "failed", Error: fmt.Sprintf("Skírnir failed: %v", failure)})
			}
		}
	}()
	err := r.attempt(ctx, h)
	switch {
	case err == nil:
	case errors.Is(err, huginn.ErrLost), errors.Is(context.Cause(ctx), huginn.ErrLost):
		h.log.Warn("the attempt was lost; dropping it")
	default:
		h.log.Error("the attempt failed", "error", err)
		if !h.reported.Load() {
			r.report(ctx, h, huginn.Result{Status: "failed", Error: "Skírnir failed: " + err.Error()})
		}
	}
}

// keep renews the lease until the result is reported, and stops the attempt once lost.
func (r *Runner) keep(ctx context.Context, h *held, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(r.config.RenewInterval())
	defer ticker.Stop()
	limit := leaseLimit
	go func() {
		for left := h.steering.left(limit); left > 0; left = h.steering.left(limit) {
			if !sleep(ctx, left) {
				return
			}
		}
		h.end(OutOfTouch)
		cancel(&harness.Error{Message: OutOfTouch})
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if h.reported.Load() {
			return
		}
		stopped, err := r.steer(ctx, h)
		if err != nil {
			return
		}
		if stopped != "" {
			h.end(stopped)
		}
	}
}

// steer renews the lease once, taking steers; it answers why the run must stop, if so.
func (r *Runner) steer(ctx context.Context, h *held) (string, error) {
	lease, err := h.steering.renew(ctx)
	if errors.Is(err, huginn.ErrLost) {
		h.cancel(err)
		return "", err
	}
	if err != nil {
		// NOTE: one missed renewal is fine; the lease outlives several intervals
		h.log.Warn("renewing failed", "error", err)
		return "", nil
	}
	if lease.Cancelled {
		return "cancelled in Huginn", nil
	}
	return "", nil
}

func (r *Runner) attempt(ctx context.Context, h *held) error {
	run, attempt := h.claim.Run, h.claim.Attempt
	h.log.Info("running", "run", run.ID, "kind", run.Kind, "executor", attempt.Executor)
	executor, ok := r.config.Executors[attempt.Executor]
	if !ok {
		r.report(ctx, h, failed("no such executor", fmt.Sprintf("no executor '%s'", attempt.Executor)))
		return nil
	}
	prompt, _ := run.Payload["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		r.report(ctx, h, failed("no prompt", "the payload has no prompt"))
		return nil
	}
	session := sessionOf(run.Payload, attempt.Executor)
	if session != "" && !sessionID.MatchString(session) {
		// NOTE: a harness would read a leading - as an option; cmd.exe runs shims, reading & and |
		r.report(ctx, h, failed("invalid session", fmt.Sprintf("invalid session '%s'", session)))
		return nil
	}
	// NOTE: a resumed session already holds what its first turn was told
	if session == "" {
		told, _ := run.Payload["instructions"].(string)
		prompt = join(strings.TrimSpace(told), AskForFiles, prompt)
	}

	r.spaces.Sweep()
	cwd, release, err := r.spaces.Hold(ctx, run.Workspace())
	if err != nil {
		return cmp.Or(context.Cause(ctx), err)
	}
	ended := false
	defer func() {
		release()
		// NOTE: no later run comes back to a workspace that only this run had
		if run.Alone() && ended {
			r.spaces.Remove(run.Workspace())
		}
	}()
	fetching, fetched := r.fetching(ctx, h)
	where, err := receiveInputs(fetching, r.client, h.claim, cwd, r.owner)
	cut := fetching.Err() != nil && !errors.Is(context.Cause(ctx), huginn.ErrLost)
	fetched()
	var missing *inputError
	if errors.As(err, &missing) {
		result := failed("inputs missing", err.Error())
		if missing.again {
			// NOTE: no harness has started, so trying again repeats nothing
			result.RetryAfter = new(int)
		}
		r.report(ctx, h, result)
		return nil
	}
	if err != nil && cut {
		result := failed("inputs too slow", "fetching the run's files took too long")
		result.RetryAfter = new(int)
		if why := r.stopped(h); why != "" {
			result = r.failure(executor, harness.Outcome{}, nil, 0, why)
		}
		r.report(ctx, h, result)
		return nil
	}
	if err != nil {
		return err
	}
	turn := harness.Turn{
		Prompt:    join(where, prompt),
		Session:   session,
		WorkerMCP: r.config.BaseURL() + "/v1/worker/mcp",
		Token:     h.claim.Token,
		Cwd:       cwd,
		Passed:    r.config.PassEnv,
		As:        r.owner,
	}
	events := &stream{client: r.client, claim: h.claim, every: r.config.EventsInterval(), log: h.log}
	// NOTE: Huginn refuses a late result, so sending the rest ends in time for it
	sending, enough := context.WithCancel(ctx)
	defer enough()
	defer time.AfterFunc(time.Until(attempt.Deadline)-h.margin()/5, enough).Stop()
	progress, quiet := context.WithCancel(sending)
	defer quiet()
	streaming, stop := context.WithCancel(progress)
	sent := make(chan struct{})
	go func() { defer close(sent); events.run(streaming, progress) }()
	result := r.turns(ctx, h, executor, turn, events)
	stop()
	defer time.AfterFunc(progressLimit, quiet).Stop()
	<-sent
	defer time.AfterFunc(deliverLimit, enough).Stop()
	var missed []string
	// NOTE: files an earlier turn left would count as something this attempt sent
	if result.Reason != sessionLost {
		missed, err = deliver(sending, r.client, h.claim, cwd, r.owner, h.log)
	}
	if errors.Is(err, huginn.ErrLost) || errors.Is(context.Cause(ctx), huginn.ErrLost) {
		return huginn.ErrLost
	}
	if err != nil {
		// NOTE: files that cannot go must not cost the run its answer
		h.log.Warn("the outbox was not delivered", "error", err)
	}
	if text, ok := result.Output["text"].(string); ok && result.Status == "succeeded" && len(missed) > 0 {
		result.Output["text"] = join(text, notDelivered(missed))
	}
	if reported := r.report(ctx, h, result); reported != nil {
		// NOTE: the files Huginn did not take are nowhere else
		ended = reported.Ended() && len(missed) == 0
	}
	return nil
}

// fetching ends once the run's inputs took too long or the attempt must stop.
func (r *Runner) fetching(ctx context.Context, h *held) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, min(r.left(h), fetchLimit))
	go func() {
		select {
		case <-h.ending:
		case <-r.stopping:
		case <-ctx.Done():
		}
		cancel()
	}()
	return ctx, cancel
}

// turns runs the turn, and one more in its session for each batch of steers.
func (r *Runner) turns(ctx context.Context, h *held, executor config.Executor, turn harness.Turn, events *stream) huginn.Result {
	logPath := filepath.Join(r.config.StatePath(), "attempts", h.claim.Attempt.ID+".jsonl")
	// The last turn that finished; a later one failing does not undo it.
	var finished *harness.Outcome
	defer func() {
		// NOTE: a used steer Huginn never hears of would come back to the next attempt
		if h.steering.unacknowledged() {
			_, _ = r.steer(ctx, h)
		}
	}()
	for {
		outcome, code, stopped, err := r.run(ctx, h, harness.For(executor), turn, logPath, events)
		if err != nil {
			result := failed(executor.Harness+" cannot start", err.Error())
			var cannot *harness.Error
			if finished != nil {
				result.Output = output(*finished)
			} else if errors.As(err, &cannot) && cannot.Retry {
				result.RetryAfter = new(int)
			} else if cannot != nil && cannot.SessionLost {
				result.Reason = sessionLost
			}
			return result
		}
		cut := stopped == ShuttingDown || stopped == PastDeadline || stopped == OutOfTouch
		broke := stopped == "" && (code != 0 || outcome.Failure != "")
		if outcome.Answer != nil && (cut || broke) {
			// NOTE: background work keeps claude after it answers, and may wake it for a turn that fails
			why := reasonOf(executor, outcome, code, stopped)
			h.log.Warn("the harness did not end well after its answer", "error", first(stopped, exited(executor, code)))
			outcome.Text = *outcome.Answer
			if outcome.Unfinished {
				why = start(r.client.Hide(strings.Join(strings.Fields(why), " "), turn.Token), whyLimit)
				outcome.Text = join(outcome.Text, "The work after this answer was cut off: "+strings.TrimSuffix(why, ".")+".")
			}
			h.steering.finish()
			return huginn.Result{Status: "succeeded", Output: output(outcome)}
		}
		if stopped == "" && code == 0 && outcome.Failure == "" && !outcome.Incomplete {
			finished = &outcome
			h.steering.finish()
			if outcome.Session == "" {
				return huginn.Result{Status: "succeeded", Output: output(outcome)}
			}
			// NOTE: steers sent since the last renewal count too
			if stopped, err = r.steer(ctx, h); err != nil {
				return failed("renewing failed", err.Error())
			}
			if stopped == "" {
				steers := h.steering.take()
				if len(steers) == 0 {
					return huginn.Result{Status: "succeeded", Output: output(outcome)}
				}
				turn.Prompt, turn.Session = strings.Join(steers, "\n\n"), outcome.Session
				continue
			}
		}
		if outcome.SessionLost && turn.Session != "" && finished == nil && stopped == "" {
			return huginn.Result{Status: "failed", Reason: sessionLost, Error: outcome.Failure}
		}
		return r.failure(executor, outcome, finished, code, stopped)
	}
}

// reasonOf says why a harness did not end well.
func reasonOf(executor config.Executor, outcome harness.Outcome, code int, stopped string) string {
	return first(stopped, outcome.Failure, outcome.LastError, outcome.Printed, exited(executor, code))
}

func exited(executor config.Executor, code int) string {
	return fmt.Sprintf("%s exited with %d before the turn finished", executor.Harness, code)
}

// failure is the result of a turn that did not finish, after the turns that did.
func (r *Runner) failure(executor config.Executor, outcome harness.Outcome, finished *harness.Outcome, code int, stopped string) huginn.Result {
	reason := reasonOf(executor, outcome, code, stopped)
	result := failed("", reason)
	// NOTE: the session holds whatever the turn did, so the next turn resumes it
	session, text := outcome.Session, outcome.Text
	if finished != nil {
		session, text = first(session, finished.Session), first(text, finished.Text)
	}
	if session != "" {
		result.Output = map[string]any{"text": text, "session": session}
	}
	if stopped == ShuttingDown && finished == nil {
		// NOTE: no reason and no wait; Huginn tries the run again if attempts remain
		result.RetryAfter = new(int)
	}
	// NOTE: a stopped turn says nothing of the quota; after a finished turn, trying
	// again elsewhere would repeat what the run already did
	if stopped == "" && finished == nil {
		limited, retryAfter := harness.RateLimit(first(outcome.Failure, outcome.LastError))
		if outcome.RateLimited || limited {
			result.Reason = "rate_limited"
			result.RetryAfter = outcome.RetryAfter
			if result.RetryAfter == nil {
				result.RetryAfter = retryAfter
			}
		}
	}
	result.Why = first(stopped, result.Reason, exited(executor, code))
	return result
}

// run runs the harness to its end; stopped says why it was stopped early.
func (r *Runner) run(ctx context.Context, h *held, turnHarness harness.Harness, turn harness.Turn, logPath string, events *stream) (outcome harness.Outcome, code int, stopped string, err error) {
	if why := r.stopped(h); why != "" {
		return outcome, -1, why, nil
	}
	launch, err := turnHarness.Launch(ctx, turn)
	if err = cmp.Or(context.Cause(ctx), err); err != nil {
		return outcome, -1, "", err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return outcome, -1, "", err
	}
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return outcome, -1, "", err
	}
	defer logFile.Close()

	// NOTE: not CommandContext, which kills only the harness; the whole group is stopped below
	cmd := exec.Command(launch.Argv[0], launch.Argv[1:]...) //nolint:noctx
	cmd.Dir, cmd.Env = turn.Cwd, launch.Env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return outcome, -1, "", err
	}
	// NOTE: a pipe of our own, so Wait returns when the harness exits, not when its
	// children let go of the output
	output, input, err := os.Pipe()
	if err != nil {
		return outcome, -1, "", err
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = input, input
	proc.Prepare(cmd, turn.As)
	group, err := proc.Start(cmd)
	_ = input.Close()
	if err != nil {
		_ = stdin.Close()
		return outcome, -1, "", &harness.Error{Message: fmt.Sprintf("%s cannot start: %v", launch.Argv[0], err)}
	}
	defer group.Close()

	talking, hangUp := context.WithCancel(ctx)
	defer hangUp()
	var inbox chan string
	if turnHarness.Listens() {
		inbox = make(chan string)
	}
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		// NOTE: a harness that exits early closes the pipe; its exit code tells why
		_ = turnHarness.Converse(talking, stdin, turn, inbox)
		_ = stdin.Close()
	}()
	read := make(chan struct{})
	go func() {
		defer close(read)
		r.read(output, logFile, turnHarness, inbox, fed, events, h.log)
	}()
	exited := make(chan struct{})
	go func() { defer close(exited); _ = cmd.Wait() }()

	deadline := time.NewTimer(max(r.left(h), 0))
	defer deadline.Stop()
	select {
	case <-exited:
	case <-h.ending:
	case <-r.stopping:
	case <-deadline.C:
	case <-ctx.Done():
	}
	select {
	case <-exited:
	default:
		stopped = first(r.stopped(h), PastDeadline)
	}
	// NOTE: whatever ended the attempt, the harness and all it started must not outlive it
	group.Stop()
	select {
	case <-exited:
	case <-time.After(Grace):
	}
	group.Kill()
	<-exited
	hangUp()
	// NOTE: a process that left the group may still hold the output open
	select {
	case <-read:
	case <-time.After(Grace):
		_ = output.Close()
		<-read
	}
	<-fed
	outcome = turnHarness.Outcome()
	outcome.Printed = start(r.client.Hide(outcome.Printed, turn.Token), printedLimit)
	return outcome, cmd.ProcessState.ExitCode(), stopped, nil
}

// read logs and folds each line the harness prints; one that listens also gets it.
func (r *Runner) read(output io.Reader, logFile io.Writer, turnHarness harness.Harness, inbox chan<- string, fed <-chan struct{}, events *stream, log *slog.Logger) {
	if inbox != nil {
		defer close(inbox)
	}
	// NOTE: one event line can be larger than any fixed buffer; ReadBytes grows as needed
	reader := bufio.NewReaderSize(output, 64<<10)
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			_, _ = logFile.Write(raw)
			line := strings.ToValidUTF8(string(raw), string(utf8.RuneError))
			for _, event := range notice(turnHarness, line, log) {
				events.add(event.Name, event.Data)
			}
			if inbox != nil {
				select {
				case inbox <- line:
				case <-fed:
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func notice(turnHarness harness.Harness, line string, log *slog.Logger) (events []harness.Event) {
	defer func() {
		// NOTE: progress is a courtesy; a line it misreads must not end the turn
		if failure := recover(); failure != nil {
			log.Error("reading progress failed", "panic", failure)
		}
	}()
	return turnHarness.Line(line)
}

// stopped says why the attempt must not go on, if it must not.
func (r *Runner) stopped(h *held) string {
	select {
	case <-h.ending:
		return h.why
	default:
	}
	select {
	case <-r.stopping:
		return ShuttingDown
	default:
	}
	if r.left(h) <= 0 {
		return PastDeadline
	}
	return ""
}

// left is the time until the harness must stop, leaving time to hand back its result.
func (r *Runner) left(h *held) time.Duration {
	return time.Until(h.claim.Attempt.Deadline) - h.margin()
}

// margin is the time kept back before the deadline to stop the harness and report.
func (h *held) margin() time.Duration {
	// NOTE: a short attempt keeps a quarter of its time, so it can still run at all
	return min(Margin, h.claim.Attempt.Deadline.Sub(h.claimed)/4)
}

// report reports the attempt's result; it answers what became of it, unless Huginn refused.
func (r *Runner) report(ctx context.Context, h *held, result huginn.Result) *huginn.Reported {
	// NOTE: Postgres, behind Huginn, stores no NUL
	result.Error = clip(r.client.Hide(strings.ReplaceAll(result.Error, "\x00", ""), h.claim.Token))
	if text, ok := result.Output["text"].(string); ok {
		result.Output["text"] = strings.ReplaceAll(text, "\x00", "")
	}
	// NOTE: a session with a token hidden in it could not be resumed
	if session, _ := result.Output["session"].(string); r.client.Hide(session, h.claim.Token) != session {
		result.Output["session"] = nil
	}
	// NOTE: an attempt out of touch still reports, and Huginn may already hold a lost one's result
	ctx = context.WithoutCancel(ctx)
	defer h.reported.Store(true)
	delay := firstBackoff
	var last error
	for try := range reportTries {
		reported, err := r.client.Report(ctx, h.claim, result)
		var refused *huginn.RefusedError
		switch {
		case err == nil:
			log := h.log.With("status", result.Status)
			if why := first(result.Why, result.Reason); why != "" {
				log = log.With("error", why)
			}
			log.Info("reported")
			return reported
		case errors.Is(err, huginn.ErrLost):
			h.log.Warn("Huginn refused the result")
			return nil
		case errors.As(err, &refused):
			if result.Reason == sessionLost {
				// NOTE: a Huginn from before this reason refuses it, but takes the failure
				h.log.Warn("Huginn does not begin runs again for a lost session", "error", err)
				result.Reason = ""
				continue
			}
			if result.Status == "failed" && result.Output == nil && result.Reason == "" && result.RetryAfter == nil {
				h.log.Error("Huginn refused the result", "error", err)
				return nil
			}
			// NOTE: a plain failure still frees the run sooner than a lapsed lease
			result = failed("result refused", clip("Huginn refused the result: "+err.Error()))
			continue
		}
		h.log.Warn("reporting failed", "error", err)
		last = err
		if try == reportTries-1 || time.Until(h.claim.Attempt.Deadline) < delay {
			break
		}
		pause(ctx, delay)
		delay = min(delay*2, lastBackoff)
	}
	if errors.Is(last, huginn.ErrBroken) && result.Output != nil && result.Reason == "" && result.RetryAfter == nil {
		// NOTE: a lapsed lease would have the finished run done again
		reasons := []string{"Huginn could not take the result: " + last.Error()}
		if text, _ := result.Output["text"].(string); text != "" && result.Status == "succeeded" {
			// NOTE: the answer itself may be what Huginn cannot store, so the reason alone comes next
			reasons = append([]string{reasons[0] + "\n\nThe answer began: " + start(r.client.Hide(text, h.claim.Token), answerLimit)}, reasons...)
		}
		for _, plain := range reasons {
			reported, err := r.client.Report(ctx, h.claim, failed("result not taken", clip(plain)))
			if errors.Is(err, huginn.ErrLost) {
				h.log.Warn("Huginn refused the result")
				return nil
			}
			if err == nil {
				h.log.Error("Huginn could not take the result", "error", last)
				return reported
			}
		}
	}
	h.log.Error("gave up reporting; Huginn will expire the attempt")
	return nil
}

// failed is a failure; why is its kind, for the log, since the reason may quote the prompt.
func failed(why, reason string) huginn.Result {
	return huginn.Result{Status: "failed", Error: reason, Why: why}
}

func output(o harness.Outcome) map[string]any {
	var session any
	if o.Session != "" {
		session = o.Session
	}
	return map[string]any{"text": o.Text, "session": session}
}

// clip keeps the end of a long error, which usually says the most.
func clip(reason string) string {
	if utf8.RuneCountInString(reason) <= errorLimit {
		return reason
	}
	runes := []rune(reason)
	return "…" + string(runes[len(runes)-errorLimit+1:])
}

// start is the beginning of a long text.
func start(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

// sessionOf is the session this executor's harness left in the conversation, if any.
func sessionOf(payload map[string]any, executor string) string {
	// NOTE: `session` is the first executor's; one taking over continues its own
	if sessions, ok := payload["sessions"].(map[string]any); ok {
		session, _ := sessions[executor].(string)
		return session
	}
	session, _ := payload["session"].(string)
	return session
}

func join(parts ...string) string {
	kept := parts[:0:0]
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "\n\n")
}

func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func pause(ctx context.Context, wait time.Duration) { _ = sleep(ctx, wait) }
