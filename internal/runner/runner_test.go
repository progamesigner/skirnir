package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/harness"
	"github.com/progamesigner/skirnir/internal/huginn"
	"github.com/progamesigner/skirnir/internal/proc"
)

var none = claimOptions{}

func TestAFailedTurnReportsWhyAndItsSession(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("a1", object{"prompt": "please fail"}, none), object{
		"status": "failed", "error": "the model failed",
		"output": object{"text": "", "session": "fresh-session"},
	})
}

func TestAHarnessThatStopsBeforeItsTurnFinishedFailsTheRun(t *testing.T) {
	for executor, want := range map[string][2]string{
		"codex":    {"codex exited with 0 before the turn finished", "working on it"},
		"claude":   {"claude exited with 0 before the turn finished", "working on it"},
		"opencode": {"Model unavailable", ""},
	} {
		e := newEnv(t)
		result := e.attempt("a12", object{"prompt": "please drop"}, claimOptions{executor: executor})
		same(t, [3]any{result["status"], result["error"], result["output"].(object)["text"]}, [3]any{"failed", want[0], want[1]})
	}
}

func TestAnErrorEventAloneDoesNotFailATurn(t *testing.T) {
	// NOTE: a turn may only call tools, and so write nothing
	same(t, newEnv(t).attempt("a13", object{"prompt": "please recover"}, claimOptions{executor: "opencode"})["status"], "succeeded")
	e := newEnv(t)
	same(t, e.attempt("a2", object{"prompt": "please warn"}, none)["status"], "succeeded")
}

func TestACancelledJobStopsTheHarnessAndSaysSo(t *testing.T) {
	e := newEnv(t)
	e.huginn.cancelWhen = e.printed("a3", "thread.started")
	started := time.Now()
	result := e.attempt("a3", object{"prompt": "please hang"}, none)
	if time.Since(started) > 10*time.Second {
		t.Fatal("the harness was not stopped")
	}
	// NOTE: the session goes back too, so the next turn resumes what this one began
	same(t, result, object{
		"status": "failed", "error": "cancelled in Huginn",
		"output": object{"text": "", "session": "fresh-session"},
	})
}

func TestAnAttemptIsStoppedInTimeToReportByItsDeadline(t *testing.T) {
	e := newEnv(t)
	defer func(m time.Duration) { Margin = m }(Margin)
	Margin = 2 * time.Second
	started := time.Now()
	result := e.attempt("a4", object{"prompt": "please hang"}, claimOptions{seconds: 10})
	// NOTE: stopped at the margin, not at the deadline itself
	if time.Since(started) > 9*time.Second {
		t.Fatal("stopped too late to report")
	}
	same(t, result, object{
		"status": "failed", "error": "the attempt reached its deadline",
		"output": object{"text": "", "session": "fresh-session"},
	})
}

func TestAnAnswerCountsThoughItsHarnessStaysForBackgroundWork(t *testing.T) {
	defer func(m time.Duration) { Margin = m }(Margin)
	Margin = 2 * time.Second
	for _, executor := range []string{"claude", "codex"} {
		answer := func(why string) object {
			text := "answer to " + AskForFiles + "\n\nplease stay"
			// NOTE: only claude was at work again; codex had merely not exited yet
			if executor == "claude" {
				text += "\n\nThe work after this answer was cut off: " + why + "."
			}
			return object{"status": "succeeded", "output": object{"text": text, "session": "fresh-session"}}
		}
		e := newEnv(t)
		same(t, e.attempt("d1", object{"prompt": "please stay"}, claimOptions{executor: executor, seconds: 8}), answer(PastDeadline))

		// NOTE: told to stop, Skírnir must not offer the finished turn to a runner again
		e = newEnv(t)
		r := e.runner()
		stopping := make(chan struct{})
		r.stopping = stopping
		go func() {
			for !exists(e.path("work", "stayed")) {
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			close(stopping)
		}()
		r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("d2", object{"prompt": "please stay"}, claimOptions{executor: executor})))
		same(t, e.huginn.results["d2"], answer(ShuttingDown))
	}
}

func TestAnAnswerCountsThoughALaterTurnOfItsHarnessFails(t *testing.T) {
	e := newEnv(t)
	// NOTE: a rate limit reported here would have another executor do the answered turn again
	same(t, e.attempt("d4", object{"prompt": "please relapse"}, claimOptions{executor: "claude"}),
		object{"status": "succeeded", "output": object{"text": "answer to " + AskForFiles + "\n\nplease relapse" +
			"\n\nThe work after this answer was cut off: You've hit your limit.", "session": "fresh-session"}})
}

func TestACancelledRunFailsThoughItsHarnessHadAnswered(t *testing.T) {
	e := newEnv(t)
	e.huginn.cancelWhen = e.printed("d3", "looking at what came back")
	result := e.attempt("d3", object{"prompt": "please stay"}, claimOptions{executor: "claude"})
	same(t, [2]any{result["status"], result["error"]}, [2]any{"failed", "cancelled in Huginn"})
}

func TestALostAttemptStopsTheHarnessAndReportsNothing(t *testing.T) {
	// NOTE: opencode's own look at the session, cut short, must not start the turn
	stuck := newEnv(t)
	stuck.huginn.lost = true
	stuck.attempt("a17", object{"prompt": "hi", "session": "stuck"}, claimOptions{executor: "opencode"})
	if _, err := os.Stat(stuck.path("state", "attempts", "a17.jsonl")); err == nil {
		t.Error("the harness started after the attempt was lost")
	}

	// NOTE: here the renewal at the end of the turn is the first to hear of it
	ended := newEnv(t)
	ended.huginn.lost = true
	r := ended.runner()
	r.config.RenewEvery = 5
	r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("a18", object{"prompt": "hi"}, none)))
	if refused := strings.Join(ended.huginn.refused, " "); strings.Contains(refused, "/result") || !strings.Contains(refused, "/lease") {
		t.Error("asked Huginn for " + refused)
	}

	e := newEnv(t)
	e.huginn.lost = true
	same(t, e.attempt("a5", object{"prompt": "please hang"}, none), object{})
}

func TestAJobForAnUnknownExecutorOrWithoutAPromptFails(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("a6", object{"prompt": "x"}, claimOptions{executor: "other"}),
		object{"status": "failed", "error": "no executor 'other'"})
	same(t, e.attempt("a7", object{"prompt": " "}, none),
		object{"status": "failed", "error": "the payload has no prompt"})
}

func TestEachExecutorContinuesItsOwnSession(t *testing.T) {
	for sessions, resumed := range map[string]string{"s-codex": "s-codex", "": ""} {
		e := newEnv(t)
		mine := object{"claude": "s-claude"}
		if sessions != "" {
			mine["codex"] = sessions
		}
		// NOTE: `session` is the first executor's; codex takes over here
		e.attempt("a10", object{"prompt": "more", "session": "s-claude", "sessions": mine}, none)
		got := args(e.call())
		found := ""
		for i, arg := range got {
			if arg == "resume" {
				found = got[i+1]
			}
		}
		same(t, found, resumed)
	}
}

func TestASessionTheHarnessLostIsReportedSoTheRunCanBeginAgain(t *testing.T) {
	for name, why := range map[string]string{
		"codex":   "Error: thread/resume: thread/resume failed: no rollout found for thread id gone (code -32600)",
		"claude":  "No conversation found with session ID: gone",
		"copilot": "Error: No session, task, or name matched 'gone'.",
		"agy":     "Session not found: gone",
		// NOTE: opencode would open an empty session instead, so Skírnir asks it first
		"opencode": "Session not found: gone",
	} {
		e := agyEnv(t)
		o := claimOptions{executor: name, key: "conv:lost"}
		left := filepath.Join(e.folder(o.key), "outbox", "earlier.txt")
		os.MkdirAll(filepath.Dir(left), 0o755)
		os.WriteFile(left, []byte("made before"), 0o644)
		e.huginn.steers = []object{steer("s1", "use tabs")}
		same(t, e.attempt("a11", object{"prompt": "more", "instructions": "You are dev.", "sessions": object{name: "gone"}}, o),
			object{"status": "failed", "reason": "session_lost", "error": why})
		// NOTE: Huginn runs it again only if the attempt did nothing that it can see
		same(t, [3]int{len(e.huginn.events["a11"]), len(e.huginn.uploads), len(e.huginn.consumed)}, [3]int{})

		e.huginn.steers = nil
		same(t, e.attempt("a12", object{"prompt": "all of it", "instructions": "You are dev.", "sessions": object{name: nil}}, o)["status"], "succeeded")
		same(t, e.call()["prompt"], "You are dev.\n\n"+AskForFiles+"\n\nall of it")
		same(t, e.huginn.uploads, []upload{{"earlier.txt", "text/plain", "made before"}})
	}
}

func TestAHuginnThatKnowsNoLostSessionStillHearsOfTheFailure(t *testing.T) {
	e := newEnv(t)
	e.huginn.refuseLost = true
	same(t, e.attempt("a13", object{"prompt": "more", "session": "gone"}, claimOptions{executor: "claude"}),
		object{"status": "failed", "error": "No conversation found with session ID: gone"})
	same(t, len(e.huginn.tried), 2)
}

func TestASessionLostAfterAFinishedTurnDoesNotRepeatTheRun(t *testing.T) {
	e := newEnv(t)
	e.huginn.steers = []object{steer("s1", "please forget")}
	same(t, e.attempt("a14", object{"prompt": "slow"}, none), object{
		"status": "failed", "error": "Error: thread/resume: thread/resume failed: no rollout found for thread id fresh-session (code -32600)",
		"output": object{"text": "answer to " + AskForFiles + "\n\nslow", "session": "fresh-session"},
	})
}

func TestALostSessionIsAPlainFailureWhenStoppedOrNeverGiven(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("a15", object{"prompt": "please forget"}, none),
		object{"status": "failed", "error": "Error: thread/resume: thread/resume failed: no rollout found for thread id fresh-session (code -32600)"})
	// NOTE: codex takes a while to exit after it refused, so a cancellation can come first
	e = newEnv(t)
	e.huginn.cancelWhen = e.printed("a16", "no rollout found")
	same(t, e.attempt("a16", object{"prompt": "please stay", "session": "gone"}, none),
		object{"status": "failed", "error": "cancelled in Huginn"})
}

func TestAPromptLargerThanAnArgumentReachesTheHarness(t *testing.T) {
	e := newEnv(t)
	prompt := strings.Repeat("x", 300_000) + " done"
	result := e.attempt("a8", object{"prompt": prompt}, none)
	same(t, e.call()["prompt"], AskForFiles+"\n\n"+prompt)
	same(t, result["status"], "succeeded")
}

func TestAnEventLineLargerThanAStreamBufferIsRead(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("a9", object{"prompt": "please big"}, none), object{
		"status": "succeeded", "output": object{"text": strings.Repeat("y", 200_000), "session": "fresh-session"},
	})
}

// serve runs the runner until Huginn has the expected results, then stops it.
func (e *env) serve(expect int, claims ...object) {
	e.t.Helper()
	e.huginn.claims, e.huginn.expect = claims, expect
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); e.runner("claim_wait: 1").Serve(ctx) }()
	select {
	case <-e.huginn.reported:
	case <-time.After(20 * time.Second):
		e.t.Fatal("Huginn got too few results")
	}
	stop()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		e.t.Fatal("serving did not stop")
	}
}

func TestServeRunsClaimedJobsAndStopsWhenAsked(t *testing.T) {
	e := newEnv(t)
	e.serve(2, claimFor("b1", object{"prompt": "one"}, none), claimFor("b2", object{"prompt": "two"}, none))
	for id, result := range e.huginn.results {
		same(t, [2]any{id, result["status"]}, [2]any{id, "succeeded"})
	}
}

func TestASpentQuotaIsReportedAsARateLimit(t *testing.T) {
	for word, retryAfter := range map[string]any{"limit": 7200, "fail": nil} {
		e := newEnv(t)
		result := e.attempt("a11", object{"prompt": "please " + word}, none)
		reason := any(nil)
		if retryAfter != nil {
			reason = "rate_limited"
		}
		same(t, [2]any{result["reason"], result["retry_after"]}, [2]any{reason, retryAfter})
	}
}

func TestTextBeforeTheSessionIsNoRateLimit(t *testing.T) {
	r := newEnv(t).runner()
	result := r.failure(r.config.Executors["codex"], harness.Outcome{Printed: "error: a quota"}, nil, 2, "")
	same(t, [2]string{result.Error, result.Reason}, [2]string{"error: a quota", ""})
}

func TestASpentQuotaFailsTheAttemptAndClaimsGoOn(t *testing.T) {
	e := newEnv(t)
	e.serve(2, claimFor("q1", object{"prompt": "please limit"}, none), claimFor("q2", object{"prompt": "two"}, none))
	limited := e.huginn.results["q1"]
	same(t, [3]any{limited["status"], limited["reason"], limited["retry_after"]}, [3]any{"failed", "rate_limited", 7200})
	// NOTE: Huginn decides what comes next; Skírnir neither retries nor rests the executor
	turns, _ := os.ReadFile(e.path("work", "turns.log"))
	same(t, strings.Fields(string(turns)), []string{"limit", "two"})
	same(t, e.huginn.results["q2"]["status"], "succeeded")
}

func TestACancelledTurnIsNoRateLimit(t *testing.T) {
	e := newEnv(t)
	e.huginn.cancelWhen = e.printed("a12", "thread.started")
	if _, ok := e.attempt("a12", object{"prompt": "quota please hang"}, none)["reason"]; ok {
		t.Fatal("a cancelled turn was taken for a spent quota")
	}
}

func TestTheLeaseIsKeptWhileTheRunWaitsForItsWorkspace(t *testing.T) {
	e := newEnv(t)
	r := e.runner()
	_, release, err := r.spaces.Hold(context.Background(), "conv:busy")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l1", object{"prompt": "hi"}, claimOptions{key: "conv:busy"})))
	}()
	time.Sleep(500 * time.Millisecond)
	e.huginn.mu.Lock()
	renewals := e.huginn.renewals
	e.huginn.mu.Unlock()
	if renewals < 3 {
		t.Fatalf("renewed %d times while waiting", renewals)
	}
	release()
	<-done
	same(t, e.huginn.results["l1"]["status"], "succeeded")
}

func TestAnAttemptLostWhileItWaitsRunsNothingAndReportsNothing(t *testing.T) {
	e := newEnv(t)
	r := e.runner()
	_, release, _ := r.spaces.Hold(context.Background(), "conv:busy")
	defer release()
	e.huginn.lost = true
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l2", object{"prompt": "hi"}, claimOptions{key: "conv:busy"})))
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the lost attempt kept waiting")
	}
	same(t, len(e.huginn.results), 0)
	if e.called() {
		t.Fatal("a harness ran for a lost attempt")
	}
}

func TestAnUnexpectedErrorIsStillReported(t *testing.T) {
	e := newEnv(t)
	defer func(r func(context.Context, *huginn.Client, *huginn.Claim, string, *proc.User) (string, error)) {
		receiveInputs = r
	}(receiveInputs)
	receiveInputs = func(context.Context, *huginn.Client, *huginn.Claim, string, *proc.User) (string, error) {
		return "", errors.New("disk on fire")
	}
	same(t, e.attempt("l3", object{"prompt": "hi"}, none), object{"status": "failed", "error": "Skírnir failed: disk on fire"})
}

func TestAHarnessThatCannotStartFailsTheRun(t *testing.T) {
	e := newEnv(t)
	r := e.runner()
	executor := r.config.Executors["claude"]
	executor.Command = e.path("missing")
	r.config.Executors["claude"] = executor
	var logged strings.Builder
	r.log = slog.New(slog.NewTextHandler(&logged, nil))
	r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l4", object{"prompt": "hi"}, claimOptions{executor: "claude"})))
	result := e.huginn.results["l4"]
	same(t, result["status"], "failed")
	if !strings.Contains(result["error"].(string), "cannot start") {
		t.Fatal(result["error"])
	}
	if !strings.Contains(logged.String(), "cannot start") {
		t.Fatal(logged.String())
	}
}

func TestALongErrorIsCutToWhatHuginnTakes(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("l6", object{"prompt": "please verbose"}, none)
	reason := result["error"].(string)
	same(t, [2]any{result["status"], len([]rune(reason))}, [2]any{"failed", errorLimit})
	if !strings.HasSuffix(reason, " end") {
		t.Fatal("the end of the error was cut")
	}
}

func TestAResultHuginnRefusesIsReportedAsAPlainFailure(t *testing.T) {
	e := newEnv(t)
	e.huginn.refuseOutputs = true
	result := e.attempt("l7", object{"prompt": "hi"}, none)
	same(t, result["status"], "failed")
	if !strings.HasPrefix(result["error"].(string), "Huginn refused the result: 422") {
		t.Fatal(result["error"])
	}
}

func TestAResultHuginnKeepsFailingOnIsReportedAsAPlainFailure(t *testing.T) {
	pause := firstBackoff
	defer func() { firstBackoff = pause }()
	firstBackoff = 10 * time.Millisecond
	e := newEnv(t)
	e.huginn.breakOutputs = true
	result := e.attempt("l13", object{"prompt": "hi"}, none)
	same(t, result["status"], "failed")
	reason := result["error"].(string)
	if !strings.HasPrefix(reason, "Huginn could not take the result: ") || !strings.Contains(reason, "\n\nThe answer began: answer to "+AskForFiles) {
		t.Fatal(reason)
	}
	// NOTE: after another pause Huginn may be well again and would have taken the result
	tried := e.huginn.tried
	same(t, len(tried), reportTries+1)
	if tried[reportTries].Sub(tried[reportTries-1]) > tried[reportTries-1].Sub(tried[reportTries-2]) {
		t.Fatal("gave the result up long after it was last tried")
	}

	firstBackoff = pause

	// NOTE: the answer itself may be what Huginn cannot store, or longer than an error may be
	for word, want := range map[string]string{"hi": "", "fail": "", "big": strings.Repeat("y", answerLimit-1) + "…"} {
		e = newEnv(t)
		e.huginn.breakOutputs, e.huginn.breakAnswers = true, word == "hi"
		_, began, quoted := strings.Cut(e.attempt("l18", object{"prompt": word}, none)["error"].(string), "The answer began: ")
		same(t, began, want)
		same(t, quoted, want != "")
	}

	// NOTE: Huginn tries a run on a spent quota again; a plain failure would end it
	e = newEnv(t)
	e.huginn.breakOutputs = true
	same(t, e.attempt("l14", object{"prompt": "please limit"}, none), object{})
}

func TestAHarnessErrorLeaksNoTokenAndIsNotLogged(t *testing.T) {
	e := newEnv(t)
	r := e.runner()
	var logged strings.Builder
	r.log = slog.New(slog.NewTextHandler(&logged, nil))
	r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l12", object{"prompt": "please leak", "session": "s1"}, none)))
	same(t, e.huginn.results["l12"]["error"], "refused [token] [token] for: please leak")
	if text := logged.String(); strings.Contains(text, "please leak") || !strings.Contains(text, "codex exited with 1") {
		t.Fatal(text)
	}
}

func TestATokenIsHiddenBeforeItsLineIsCutOrQuoted(t *testing.T) {
	// NOTE: neither is whole on any line
	same(t, newEnv(t).attempt("l20", object{"prompt": "please escape"}, none)["error"], "[token]")
	same(t, newEnv(t).attempt("l21", object{"prompt": "please split"}, claimOptions{executor: "opencode"})["output"].(object)["text"], "[token]")

	// NOTE: a session with the token in it cannot be resumed once hidden, so none is kept
	same(t, newEnv(t).attempt("l24", object{"prompt": "please name"}, none)["output"].(object)["session"], nil)
	tool := agyEnv(t)
	tool.attempt("l25", object{"prompt": "please name"}, claimOptions{executor: "agy"})
	if sent := fmt.Sprint(tool.huginn.events["l25"]); strings.Contains(sent, "token-l25") || !strings.Contains(sent, "curl [token]") {
		t.Error(sent)
	}

	// NOTE: a token that is also a word of the harness's own events
	named := newEnv(t)
	runner := named.runner()
	runner.client.Token = "turn"
	runner.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l22", object{"prompt": "hi"}, none)))
	same(t, named.huginn.results["l22"]["status"], "succeeded")

	same(t, newEnv(t).attempt("l15", object{"prompt": "please crop"}, none)["error"], "error "+strings.Repeat("x", 485)+"[token]z…")
	answer := newEnv(t).attempt("l16", object{"prompt": "please leak"}, claimOptions{executor: "claude"})["output"].(object)["text"].(string)
	if !strings.HasSuffix(answer, "cut off: refused [token].") {
		t.Fatal(answer)
	}

	e := newEnv(t)
	e.write("listing.fail", nil)
	r := e.runner()
	var logged strings.Builder
	r.log = slog.New(slog.NewTextHandler(&logged, nil))
	r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l17", object{"prompt": "hi"}, none)))
	if why := e.huginn.results["l17"]["error"].(string); strings.Contains(why, "l17") || !strings.Contains(why, "cannot list") {
		t.Fatal(why)
	}
	if text := logged.String(); strings.Contains(text, "cannot list") || !strings.Contains(text, "codex cannot start") {
		t.Fatal(text)
	}
}

func TestAResultCarriesNoNULWhichHuginnCannotStore(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("l15", object{"prompt": "please nul"}, none)["output"].(object)["text"], "onetwo")
}

func TestNoHarnessStartsOnceSkirnirIsStopping(t *testing.T) {
	e := newEnv(t)
	r := e.runner()
	stopped := make(chan struct{})
	close(stopped)
	r.stopping = stopped
	r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l8", object{"prompt": "hi"}, none)))
	// NOTE: no reason and no wait, so Huginn offers the run again if attempts remain
	same(t, e.huginn.results["l8"], object{"status": "failed", "error": ShuttingDown, "retry_after": 0})
	if e.called() {
		t.Fatal("a harness started while stopping")
	}
}

func TestStoppingSkirnirStopsTheHarnessUnderWay(t *testing.T) {
	e := newEnv(t)
	r := e.runner()
	stopping := make(chan struct{})
	r.stopping = stopping
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Attempt(context.Background(), decode[huginn.Claim](t, claimFor("l9", object{"prompt": "please hang"}, none)))
	}()
	time.Sleep(time.Second)
	close(stopping)
	select {
	case <-done:
	case <-time.After(Grace + 5*time.Second):
		t.Fatal("the harness was not stopped")
	}
	same(t, e.huginn.results["l9"], object{
		"status": "failed", "error": ShuttingDown, "retry_after": 0,
		"output": object{"text": "", "session": "fresh-session"},
	})
}

func TestASessionAnOptionParserOrAShellWouldReadIsRefused(t *testing.T) {
	for _, session := range []string{"--yolo", "a&calc", "x|y", "s 1", "%PATH%"} {
		e := newEnv(t)
		same(t, e.attempt("l10", object{"prompt": "hi", "session": session}, none),
			object{"status": "failed", "error": "invalid session '" + session + "'"})
	}
}

func TestAGarbledRenewalDoesNotEndTheRenewals(t *testing.T) {
	e := newEnv(t)
	e.huginn.garbled = 2
	result := e.attempt("l11", object{"prompt": "please slow"}, none)
	same(t, result["status"], "succeeded")
	if e.huginn.renewals <= 2 {
		t.Fatal("renewals stopped after a garbled answer")
	}
}

func TestAHarnessStopsBeforeALeaseThatIsNotRenewedLapses(t *testing.T) {
	defer func(l time.Duration) { leaseLimit = l }(leaseLimit)
	leaseLimit = time.Second
	// NOTE: neither a renewal nor progress that hangs may hold up the stop or its report
	for _, stuck := range []string{"", "/lease", "/events"} {
		e := newEnv(t)
		e.huginn.garbled, e.huginn.stuck = 1000, stuck
		start := time.Now()
		same(t, e.attempt("l13", object{"prompt": "please hang"}, claimOptions{seconds: 30})["error"], OutOfTouch)
		if took := time.Since(start); took > 4*time.Second {
			t.Errorf("%q: reported after %s", stuck, took)
		}
	}
}

func TestAnAttemptOutOfTouchReportsUntilItsDeadlineOnly(t *testing.T) {
	r := newEnv(t).runner()
	r.client = huginn.New("http://127.0.0.1:1", "runner-key")
	claim := decode[huginn.Claim](t, claimFor("l23", nil, none))
	claim.Attempt.Deadline = time.Now().Add(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	defer func(d time.Duration) { firstBackoff = d }(firstBackoff)
	firstBackoff = 50 * time.Millisecond
	start := time.Now()
	r.report(ctx, &held{claim: claim, log: r.log}, failed("", "x"))
	if took := time.Since(start); took > time.Second {
		t.Fatalf("still reporting after %s", took)
	}
}

func TestARenewalAtTheEndOfATurnKeepsTheHarnessToo(t *testing.T) {
	defer func(l time.Duration) { leaseLimit = l }(leaseLimit)
	leaseLimit = time.Second
	e := newEnv(t)
	r, claim := e.runner(), decode[huginn.Claim](t, claimFor("l14", nil, none))
	c, err := config.Parse([]byte("huginn: " + e.server.URL + "/huginn/\nexecutors: {codex: {harness: codex}}\nrenew_every: 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.config = c
	h := &held{claim: claim, steering: newSteering(r.client, claim), log: r.log, ending: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	defer time.AfterFunc(700*time.Millisecond, func() { _, _ = r.steer(ctx, h) }).Stop()
	r.keep(ctx, h, func(error) {})
	same(t, r.stopped(h), "")
}

func TestAShortAttemptStillRuns(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("l12", object{"prompt": "hi"}, claimOptions{seconds: 8})["status"], "succeeded")
}

func steer(id, text string) object {
	return object{"id": id, "text": text, "created_at": time.Now().Format(time.RFC3339)}
}

// turns counts the turns the attempt ran, by the sessions codex opened or resumed.
func (e *env) turns(attempt string) int {
	log, _ := os.ReadFile(e.path("state", "attempts", attempt+".jsonl"))
	return strings.Count(string(log), "thread.started")
}

func TestSteersRunOnceEachInTheSameSessionAndAreAcknowledged(t *testing.T) {
	// NOTE: a slow turn hears of them while it runs; a quick one when it ends
	for _, prompt := range []string{"slow", "quick"} {
		e := newEnv(t)
		e.huginn.steers = []object{steer("s1", "use tabs"), steer("s2", "and fix the tests")}
		result := e.attempt("t1", object{"prompt": prompt}, none)
		seen := e.call()
		same(t, args(seen)[len(args(seen))-3:], []string{"resume", "fresh-session", "-"})
		same(t, seen["prompt"], "use tabs\n\nand fix the tests")
		same(t, result, object{"status": "succeeded", "output": object{"text": "answer to use tabs\n\nand fix the tests", "session": "fresh-session"}})
		consumed := map[string]bool{}
		for _, id := range e.huginn.consumed {
			consumed[id] = true
		}
		same(t, consumed, map[string]bool{"s1": true, "s2": true})
		same(t, e.turns("t1"), 2)
	}
}

func TestASteerAfterAFailedTurnIsLeftForTheNextAttempt(t *testing.T) {
	e := newEnv(t)
	e.huginn.steers = []object{steer("s1", "use tabs")}
	result := e.attempt("t2", object{"prompt": "please fail"}, none)
	same(t, result["status"], "failed")
	same(t, e.call()["prompt"], AskForFiles+"\n\nplease fail")
	same(t, len(e.huginn.consumed), 0)
}

func TestASteerWhoseTurnFailedIsNotAcknowledged(t *testing.T) {
	e := newEnv(t)
	e.huginn.steers = []object{steer("s1", "please fail")}
	result := e.attempt("t3", object{"prompt": "slow"}, none)
	same(t, result["status"], "failed")
	// NOTE: the text of the last turn that finished
	same(t, result["output"], object{"text": "answer to " + AskForFiles + "\n\nslow", "session": "fresh-session"})
	same(t, len(e.huginn.consumed), 0)
}

func TestASpentQuotaAfterAFinishedTurnIsNoRateLimit(t *testing.T) {
	// NOTE: Huginn would run the whole run again elsewhere, repeating the first turn
	e := newEnv(t)
	e.huginn.steers = []object{steer("s1", "please limit")}
	result := e.attempt("t4", object{"prompt": "slow"}, none)
	same(t, result["status"], "failed")
	if _, ok := result["reason"]; ok {
		t.Fatal("reported a rate limit after a finished turn")
	}
}

func TestATurnStreamsItsMessagesAndToolCalls(t *testing.T) {
	e := newEnv(t)
	e.attempt("s1", object{"prompt": "tool"}, none)
	same(t, e.huginn.events["s1"], []object{
		{"seq": 1, "event": "tool", "data": object{"name": "command_execution", "phase": "started"}},
		{"seq": 2, "event": "tool", "data": object{"name": "command_execution", "phase": "finished"}},
		{"seq": 3, "event": "progress", "data": object{"text": "answer to " + AskForFiles + "\n\ntool"}},
	})
}

func TestALostEventReplyRepeatsTheSequenceButReportsOneAnswer(t *testing.T) {
	e := newEnv(t)
	e.huginn.dropFirstEventReply = true
	text := "answer to " + AskForFiles + "\n\nhello"
	same(t, e.attempt("s3", object{"prompt": "hello"}, none), object{
		"status": "succeeded", "output": object{"text": text, "session": "fresh-session"},
	})
	same(t, e.huginn.eventSeqs, []int{1, 1})
	same(t, e.huginn.events["s3"], []object{
		{"seq": 1, "event": "progress", "data": object{"text": text}},
	})
	same(t, len(e.huginn.tried), 1)
}

func TestALostResultReplyRepeatsOnlyTheReport(t *testing.T) {
	e := newEnv(t)
	e.huginn.dropFirstResultReply = true
	e.serve(1, claimFor("s4", object{"prompt": "hello"}, claimOptions{mode: "isolated"}))
	want := object{"status": "succeeded", "output": object{"text": "answer to " + AskForFiles + "\n\nhello", "session": "fresh-session"}}
	same(t, e.huginn.reports, []object{want, want})
	same(t, e.huginn.results, map[string]object{"s4": want})
	same(t, e.huginn.eventSeqs, []int{1})
	turns, _ := os.ReadFile(e.path("work", "turns.log"))
	same(t, strings.Fields(string(turns)), []string{"hello"})
	same(t, exists(e.folder("run:run-s4")), false)
}

func TestAnInterruptedReportLeavesTheRunToHuginn(t *testing.T) {
	for _, run := range []string{"cancelled", "taken over"} {
		t.Run(run, func(t *testing.T) {
			e := newEnv(t)
			e.huginn.resultFault = func(w http.ResponseWriter, n int) bool {
				if n == 1 {
					panic(http.ErrAbortHandler)
				}
				if run == "taken over" {
					w.WriteHeader(http.StatusConflict)
					return true
				}
				e.huginn.runStatus = "cancelled"
				return false
			}
			got := e.attempt("s5", object{"prompt": "hi"}, claimOptions{mode: "isolated"})
			same(t, len(e.huginn.reports), 2)
			same(t, e.huginn.reports[0]["status"], "succeeded")
			same(t, e.huginn.reports[1], e.huginn.reports[0])
			same(t, e.turns("s5"), 1)
			same(t, exists(e.folder("run:run-s5")), run == "taken over")
			if run == "taken over" {
				same(t, got, object{})
			} else {
				same(t, got, e.huginn.reports[0])
			}
		})
	}
}

func TestLosingTheAttemptStopsEvenAFallbackReport(t *testing.T) {
	e := newEnv(t)
	e.huginn.breakOutputs = true
	e.huginn.resultFault = func(w http.ResponseWriter, n int) bool {
		if n > reportTries {
			w.WriteHeader(http.StatusConflict)
			return true
		}
		return false
	}
	same(t, e.attempt("s6", object{"prompt": "hi"}, none), object{})
	same(t, len(e.huginn.reports), reportTries+1)
	same(t, e.huginn.reports[reportTries]["status"], "failed")
}

func TestALostAttemptStopsReportsEvenWhenTheReplyBreaksOff(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusConflict} {
		for _, fallback := range []bool{false, true} {
			e := newEnv(t)
			e.huginn.breakOutputs = fallback
			want := 1
			if fallback {
				want += reportTries
			}
			e.huginn.resultFault = func(w http.ResponseWriter, n int) bool {
				if n >= want {
					interruptReply(w, status)
				}
				return false
			}
			same(t, e.attempt("s7", object{"prompt": "hi"}, none), object{})
			same(t, len(e.huginn.reports), want)
		}
	}
}
