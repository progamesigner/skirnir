package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/proc"
)

func executor(name string) config.Executor {
	return config.Executor{Harness: name, Command: name, MCPServer: "huginn"}
}

// fold feeds the lines to a fresh harness and answers its events and outcome.
func fold(h Harness, lines ...any) ([]Event, Outcome) {
	var events []Event
	for _, line := range lines {
		text, ok := line.(string)
		if !ok {
			data, _ := json.Marshal(line)
			text = string(data)
		}
		events = append(events, h.Line(text+"\n")...)
	}
	return events, h.Outcome()
}

type obj = map[string]any

func tools(name string, phases ...string) []Event {
	var out []Event
	for _, phase := range phases {
		out = append(out, tool(name, phase)...)
	}
	return out
}

func check(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got: %#v\nwant: %#v", got, want)
	}
}

func TestCodexKeepsTheLastAnswerAndIgnoresNoise(t *testing.T) {
	completed := func(kind, text string) obj {
		return obj{"type": "item.completed", "item": obj{"type": kind, "text": text}}
	}
	_, outcome := fold(For(executor("codex")), "not json",
		obj{"type": "thread.started", "thread_id": "t"},
		completed("agent_message", "a"), completed("reasoning", "r"), completed("agent_message", "b"))
	check(t, [3]string{outcome.Session, outcome.Text, outcome.Failure}, [3]string{"t", "b", ""})
}

func TestCodexTellsOfItsMessagesAndTools(t *testing.T) {
	command := obj{"id": "item_1", "type": "command_execution", "status": "in_progress"}
	failed := obj{"id": "item_1", "type": "command_execution", "status": "failed"}
	events, _ := fold(For(executor("codex")),
		obj{"type": "item.completed", "item": obj{"type": "agent_message", "text": "On it."}},
		obj{"type": "item.started", "item": command},
		obj{"type": "item.completed", "item": failed},
		obj{"type": "item.completed", "item": obj{"type": "reasoning", "text": "hm"}},
		obj{"type": "item.started", "item": obj{"type": "mcp_tool_call", "tool": "react"}})
	want := slices.Concat(said("On it."), tools("command_execution", "started", "failed"), tools("react", "started"))
	check(t, events, want)
}

func TestClaudePrefersTheResultAndFallsBackToTheStreamedText(t *testing.T) {
	blocks := []any{obj{"type": "tool_use", "name": "Read"}, obj{"type": "text", "text": "partial"}}
	_, outcome := fold(For(executor("claude")),
		obj{"type": "system", "subtype": "init", "session_id": "s"},
		obj{"type": "assistant", "message": obj{"content": blocks}},
		obj{"type": "result", "subtype": "error_max_turns", "is_error": true})
	check(t, [3]string{outcome.Session, outcome.Text, outcome.Failure}, [3]string{"s", "partial", "error_max_turns"})
}

func TestClaudeLeavesWorkUnfinishedWithAnOpenTaskOrALaterTurn(t *testing.T) {
	tasks := func(open ...any) obj {
		return obj{"type": "system", "subtype": "background_tasks_changed", "tasks": append([]any{}, open...)}
	}
	answer := obj{"type": "result", "subtype": "success", "is_error": false, "result": "done"}
	limit := obj{"type": "result", "is_error": true, "result": "You've hit your limit"}
	turn := obj{"type": "assistant", "message": obj{"content": []any{obj{"type": "text", "text": "looking"}}}}
	for name, c := range map[string]struct {
		lines      []any
		unfinished bool
	}{
		"nothing was open":         {[]any{turn, answer}, false},
		"the task ended before":    {[]any{tasks("t"), tasks(), answer}, false},
		"a task was open":          {[]any{tasks("t"), answer}, true},
		"stopped, claude ended it": {[]any{tasks("t"), answer, tasks()}, true},
		"the task woke claude":     {[]any{tasks("t"), answer, tasks(), turn}, true},
		"the later turn answered":  {[]any{tasks("t"), answer, tasks(), turn, answer}, false},
		"the later turn failed":    {[]any{answer, limit}, true},
		"the only turn failed":     {[]any{turn, limit}, false},
	} {
		_, outcome := fold(For(executor("claude")), c.lines...)
		if outcome.Unfinished != c.unfinished {
			t.Errorf("%s: unfinished is %t", name, outcome.Unfinished)
		}
	}
}

func TestClaudeTellsOfItsMessagesAndTools(t *testing.T) {
	use := obj{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": obj{}}
	result := obj{"type": "tool_result", "tool_use_id": "toolu_1", "is_error": false}
	events, outcome := fold(For(executor("claude")),
		obj{"type": "assistant", "message": obj{"content": []any{obj{"type": "thinking"}, use}}},
		obj{"type": "user", "message": obj{"content": []any{result}}},
		obj{"type": "assistant", "message": obj{"content": []any{obj{"type": "text", "text": "done"}}}},
		obj{"type": "result", "result": "done"})
	check(t, events, slices.Concat(tools("Bash", "started", "finished"), said("done")))
	check(t, outcome.Text, "done")
}

func TestCopilotTellsOfItsMessagesAndTools(t *testing.T) {
	events, _ := fold(For(executor("copilot")),
		obj{"type": "assistant.message", "data": obj{"content": "", "toolRequests": []any{obj{}}}},
		obj{"type": "tool.execution_start", "data": obj{"toolCallId": "t", "toolName": "bash"}},
		obj{"type": "tool.execution_complete", "data": obj{"toolCallId": "t", "success": true}},
		obj{"type": "assistant.message", "data": obj{"content": "done"}})
	check(t, events, slices.Concat(tools("bash", "started", "finished"), said("done")))
}

func TestOnlyAnErrorIsKeptOfTheTextBeforeTheSession(t *testing.T) {
	refusal := "error: unexpected argument '--x' found"
	for _, name := range []string{"codex", "copilot", "opencode"} {
		for want, lines := range map[string][]any{
			"":                                  {"checking for updates", "my prompt"},
			refusal:                             {"my prompt", refusal, "", "For more information, try '--help'."},
			"error" + strings.Repeat("x", 4091): {"error" + strings.Repeat("x", 9000)},
		} {
			_, outcome := fold(For(executor(name)), lines...)
			check(t, [2]string{outcome.Printed, outcome.LastError}, [2]string{want, ""})
		}
	}
}

func TestCopilotAndOpencodeIgnoreNoise(t *testing.T) {
	for _, name := range []string{"copilot", "opencode"} {
		_, outcome := fold(For(executor(name)), "not json", "[]")
		check(t, [2]string{outcome.Session, outcome.Text}, [2]string{"", ""})
	}
}

func TestOpencodeTellsOfItsMessagesAndTools(t *testing.T) {
	state := obj{"status": "error", "error": "rejected"}
	events, _ := fold(For(executor("opencode")),
		obj{"type": "text", "part": obj{"type": "text", "text": "Running it."}},
		obj{"type": "tool_use", "part": obj{"type": "tool", "tool": "shell", "state": state}},
		obj{"type": "step_finish", "part": obj{"type": "step-finish"}})
	check(t, events, slices.Concat(said("Running it."), tools("shell", "failed")))
}

func update(fields obj) obj {
	return obj{"method": "session/update", "params": obj{"sessionId": "s", "update": fields}}
}

func TestAgyKeepsTheTextAfterTheLastToolCall(t *testing.T) {
	_, outcome := fold(For(executor("agy")), "agy acp starting", "[]",
		update(obj{"sessionUpdate": "agent_message_chunk", "content": obj{"type": "text", "text": "checking"}}),
		update(obj{"sessionUpdate": "tool_call", "toolCallId": "t"}),
		update(obj{"sessionUpdate": "agent_message_chunk", "content": obj{"type": "text", "text": "done"}}),
		obj{"id": 3, "result": obj{"stopReason": "end_turn"}})
	check(t, [3]string{outcome.Session, outcome.Text, outcome.Failure}, [3]string{"s", "done", ""})
}

func TestAgyStreamsItsWordsAndTellsOfItsTools(t *testing.T) {
	events, _ := fold(For(executor("agy")),
		update(obj{"sessionUpdate": "agent_message_chunk", "content": obj{"type": "text", "text": "Hi"}}),
		update(obj{"sessionUpdate": "tool_call", "toolCallId": "t", "title": "Read file"}),
		update(obj{"sessionUpdate": "tool_call_update", "toolCallId": "t", "status": "in_progress"}),
		update(obj{"sessionUpdate": "tool_call_update", "toolCallId": "t", "status": "completed"}))
	want := slices.Concat([]Event{{"delta", obj{"text": "Hi"}}}, tools("Read file", "started", "finished"))
	check(t, events, want)
}

func TestAgyTellsNothingOfTheHistoryALoadedSessionReplays(t *testing.T) {
	// NOTE: a home with no agy config, so launching refuses nothing
	t.Setenv("HOME", t.TempDir())
	h := For(executor("agy"))
	if _, err := h.Launch(context.Background(), Turn{Prompt: "more", Session: "s1", Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	chunk := func(text string) obj {
		return obj{"method": "session/update", "params": obj{"update": obj{"sessionUpdate": "agent_message_chunk", "content": obj{"text": text}}}}
	}
	events, _ := fold(h, obj{"id": 1, "result": obj{"protocolVersion": 1}}, chunk("an old answer"),
		obj{"id": 2, "result": obj{}}, chunk("new"))
	check(t, events, []Event{{"delta", obj{"text": "new"}}})
}

func TestASessionTheHarnessDoesNotKnowIsLost(t *testing.T) {
	unknown := "No conversation found with session ID: s"
	result := func(fields obj) obj {
		return obj{"type": "result", "is_error": true, "session_id": "s", "errors": []any{fields["error"]}, "startup_failure_reason": fields["why"]}
	}
	refused := func(id, code int, why string) obj { return obj{"id": id, "error": obj{"code": code, "message": why}} }
	started, loaded := obj{"id": 1, "result": obj{"protocolVersion": 1}}, obj{"id": 2, "result": obj{}}
	codex := "Error: thread/resume: thread/resume failed: no rollout found for thread id s (code -32600)"
	copilot := "Error: No session, task, or name matched 's'."
	for _, c := range []struct {
		harness string
		lines   []any
		failure string
		lost    bool
	}{
		// NOTE: as each CLI printed it when told to continue a session it never had
		{"codex", []any{"WARNING: proceeding, even though we could not create PATH aliases", codex}, codex, true},
		{"claude", []any{unknown, result(obj{"error": unknown, "why": "resume_target_not_found"})}, unknown, true},
		{"copilot", []any{copilot, "", "To resume by name:                copilot --resume=<name>"}, copilot, true},
		{"agy", []any{started, refused(2, -32002, "Session not found: s")}, "Session not found: s", true},

		{"codex", []any{obj{"type": "thread.started", "thread_id": "s"}, codex}, "", false},
		{"codex", []any{"Error: thread/resume: thread/resume failed: not logged in"}, "", false},
		{"claude", []any{result(obj{"error": "the model failed"})}, "the model failed", false},
		{"copilot", []any{obj{"type": "session.start", "data": obj{"sessionId": "s"}}, copilot}, "", false},
		{"agy", []any{started, refused(2, -32000, "Authentication required")}, "Authentication required", false},
		{"agy", []any{started, loaded, refused(3, -32002, "no such file")}, "no such file", false},
	} {
		events, outcome := fold(For(executor(c.harness)), c.lines...)
		check(t, len(events), 0)
		check(t, [2]any{outcome.SessionLost, outcome.Failure}, [2]any{c.lost, c.failure})
	}
}

func TestRateLimitReadsTheError(t *testing.T) {
	seconds := func(n int) *int { return &n }
	for text, want := range map[string]struct {
		limited bool
		after   *int
	}{
		"Rate limit reached for requests":           {true, nil},
		"429 Too Many Requests; try again in 30s":   {true, seconds(30)},
		"usage limit hit, try again in 1.5 minutes": {true, seconds(90)},
		"quota exhausted, try again in 30 days":     {true, seconds(LongestRest)},
		"the model failed":                          {false, nil},
		"write failed: Disk quota exceeded":         {false, nil},
	} {
		limited, after := RateLimit(text)
		if limited != want.limited || !reflect.DeepEqual(after, want.after) {
			t.Errorf("%q: got %v %v", text, limited, after)
		}
	}
}

func environment(t *testing.T, e config.Executor, turn Turn) map[string]string {
	t.Helper()
	launch, err := For(e).Launch(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, entry := range launch.Env {
		for i := range entry {
			if entry[i] == '=' {
				env[entry[:i]] = entry[i+1:]
				break
			}
		}
	}
	return env
}

func TestAHarnessSeesOnlyWhatItNeedsOfTheEnvironment(t *testing.T) {
	t.Setenv("SLEIPNIR_SECRET", "mine")
	t.Setenv("GH_TOKEN", "repo-only")
	t.Setenv("LC_ALL", "C.UTF-8")
	env := environment(t, executor("claude"), Turn{Token: "attempt-key", Cwd: t.TempDir(), Passed: []string{"GH_TOKEN"}})
	if _, ok := env["SLEIPNIR_SECRET"]; ok {
		t.Fatal("a secret of the runner reached the harness")
	}
	check(t, [4]string{env["GH_TOKEN"], env["LC_ALL"], env["PATH"], env[JobCredentialEnv]},
		[4]string{"repo-only", "C.UTF-8", os.Getenv("PATH"), "attempt-key"})
}

func TestClaudeAIConnectorsStayOnOnlyWhenAsked(t *testing.T) {
	e := executor("claude")
	turn := Turn{Cwd: t.TempDir()}
	check(t, environment(t, e, turn)["ENABLE_CLAUDEAI_MCP_SERVERS"], "false")
	e.AccountConnectors = true
	if _, ok := environment(t, e, turn)["ENABLE_CLAUDEAI_MCP_SERVERS"]; ok {
		t.Fatal("connectors were turned off")
	}
}

func TestAnotherUsersHarnessGetsItsHomeNotTheRunners(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/0")
	env := environment(t, executor("claude"), Turn{Cwd: t.TempDir(), As: &proc.User{Name: "agent", Home: "/home/agent"}})
	check(t, [3]string{env["HOME"], env["USER"], env["XDG_RUNTIME_DIR"]}, [3]string{"/home/agent", "agent", ""})
}

func TestAgyWithAHomeReadsItsAccountThereAndNotUnderGemini(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	write := func(dir, name string) {
		os.MkdirAll(filepath.Join(dir, "config"), 0o755)
		os.WriteFile(filepath.Join(dir, "config", "mcp_config.json"), []byte(`{"mcpServers": {"`+name+`": {}}}`), 0o644)
	}
	write(filepath.Join(home, ".gemini"), "mine")
	e := executor("agy")
	e.Home = "~/.gemini-runs"
	runs := filepath.Join(home, ".gemini-runs")
	launch, err := For(e).Launch(context.Background(), Turn{Prompt: "hi", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	check(t, launch.Argv, []string{"agy", "acp", "--gemini-dir", runs})
	write(runs, "theirs")
	_, err = For(e).Launch(context.Background(), Turn{Prompt: "hi", Cwd: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "'theirs'") {
		t.Fatal(err)
	}
}

func TestAgyFollowsAnMCPConfigLinkedFromElsewhereWithoutRunAs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	outside := filepath.Join(t.TempDir(), "mcp_config.json")
	os.WriteFile(outside, []byte(`{"mcpServers": {"mine": {}}}`), 0o644)
	cwd := t.TempDir()
	os.Mkdir(filepath.Join(cwd, ".agents"), 0o755)
	if err := os.Symlink(outside, filepath.Join(cwd, ".agents", "mcp_config.json")); err != nil {
		t.Skip("cannot make a link here:", err)
	}
	_, err := For(executor("agy")).Launch(context.Background(), Turn{Prompt: "hi", Cwd: cwd})
	if err == nil || !strings.Contains(err.Error(), "'mine'") {
		t.Fatal(err)
	}
}
