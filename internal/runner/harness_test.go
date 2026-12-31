package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/harness"
	"github.com/progamesigner/skirnir/internal/huginn"
)

var fresh = "You are dev.\n\n" + AskForFiles + "\n\nfix it"

func (e *env) mcpURL() string { return e.server.URL + "/huginn/v1/worker/mcp" }

func TestAFreshTurnRunsCodexWithInstructionsAndWorkerMCP(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("c1", object{"prompt": "fix it", "instructions": "You are dev.", "session": nil}, none)
	seen := e.call()
	got := args(seen)
	same(t, got[:2], []string{"exec", "--json"})
	for _, want := range []string{
		"mcp_servers.huginn.url=" + quote(e.mcpURL()),
		`mcp_servers.huginn.bearer_token_env_var="HUGINN_JOB_TOKEN"`,
	} {
		if !slices.Contains(got, want) {
			t.Fatalf("no %s in %v", want, got)
		}
	}
	same(t, got[len(got)-3:], []string{"--sandbox", "workspace-write", "-"})
	same(t, strings.Count(strings.Join(got, " "), "--disable apps --disable plugins"), 1)
	same(t, seen["prompt"], fresh)
	if slices.Contains(got, "resume") {
		t.Fatal("a fresh turn resumed")
	}
	same(t, [2]any{seen["token"], seen["home"]}, [2]any{"token-c1", e.path("codex-home")})
	same(t, result, object{"status": "succeeded", "output": object{"text": "answer to " + fresh, "session": "fresh-session"}})
	log, _ := os.ReadFile(e.path("state", "attempts", "c1.jsonl"))
	if !strings.Contains(string(log), `"thread.started"`) {
		t.Fatal("the attempt's log lacks what codex printed")
	}
}

func TestATurnWithASessionResumesItWithoutRepeatingInstructions(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("c2", object{"prompt": "-more", "instructions": "You are dev.", "session": "s1"}, none)
	seen := e.call()
	got := args(seen)
	same(t, [2]any{got[len(got)-3:], seen["prompt"]}, [2]any{[]string{"resume", "s1", "-"}, "-more"})
	same(t, result["output"], object{"text": "answer to -more", "session": "s1"})
}

func TestTheAccountMCPServersAreOffUnlessKept(t *testing.T) {
	e := newEnv(t)
	e.write("servers.json", []object{
		{"name": "muninn", "enabled": true}, {"name": "context7", "enabled": true},
		{"name": "idle", "enabled": false}, {"name": "huginn", "enabled": true},
	})
	e.keep = []string{"context7"}
	e.attempt("c3", object{"prompt": "hi"}, none)
	var switches []string
	for _, arg := range args(e.call()) {
		if strings.HasSuffix(arg, "enabled=false") {
			switches = append(switches, arg)
		}
	}
	same(t, switches, []string{"mcp_servers.muninn.enabled=false"})
}

func TestAnMCPServerThatCannotBeTurnedOffFailsTheJob(t *testing.T) {
	e := newEnv(t)
	e.write("servers.json", []object{{"name": "team.memory", "enabled": true}})
	same(t, e.attempt("c4", object{"prompt": "hi"}, none), object{
		"status": "failed", "error": "MCP server 'team.memory' cannot be turned off; rename it or keep it",
	})
	if e.called() {
		t.Fatal("codex ran with a server it could not turn off")
	}
}

func TestAListingThatTimesOutLeavesTheRunToHuginnToTryAgain(t *testing.T) {
	e := newEnv(t)
	e.write("listing.hang", "")
	before := harness.ListTimeout
	harness.ListTimeout = 200 * time.Millisecond
	t.Cleanup(func() { harness.ListTimeout = before })
	same(t, e.attempt("c7", object{"prompt": "hi"}, none), object{
		"status": "failed", "error": "codex mcp list --json timed out", "retry_after": 0,
	})
	if e.called() {
		t.Fatal("codex ran after its listing timed out")
	}
}

func TestAccountConnectorsStayOnOnlyWhenAsked(t *testing.T) {
	e := newEnv(t)
	e.attempt("c5", object{"prompt": "hi"}, none)
	r := e.runner()
	executor := r.config.Executors["codex"]
	executor.AccountConnectors = true
	r.config.Executors["codex"] = executor
	r.Attempt(t.Context(), decode[huginn.Claim](t, claimFor("c6", object{"prompt": "hi"}, none)))
	if slices.Contains(args(e.call()), "--disable") {
		t.Fatal("connectors were turned off")
	}
}

func TestAClaudeTurnRunsWithOnlyTheWorkerMCP(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("d1", object{"prompt": "fix it", "instructions": "You are dev."}, claimOptions{executor: "claude"})
	seen := e.call()
	got := args(seen)
	same(t, got[:4], []string{"-p", "--output-format", "stream-json", "--verbose"})
	var config any
	_ = json.Unmarshal([]byte(got[slices.Index(got, "--mcp-config")+1]), &config)
	same(t, config, object{"mcpServers": object{"huginn": object{
		"type": "http", "url": e.mcpURL(), "headers": object{"Authorization": "Bearer ${HUGINN_JOB_TOKEN}"},
	}}})
	if !slices.Contains(got, "--strict-mcp-config") || slices.Contains(got, "--resume") {
		t.Fatal(got)
	}
	same(t, got[len(got)-2:], []string{"--permission-mode", "acceptEdits"})
	same(t, seen["prompt"], fresh)
	same(t, [3]any{seen["token"], seen["home"], seen["connectors"]}, [3]any{"token-d1", e.path("claude-home"), "false"})
	same(t, result, object{"status": "succeeded", "output": object{"text": "answer to " + fresh, "session": "fresh-session"}})
}

func TestAClaudeTurnWithASessionResumesIt(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("d2", object{"prompt": "-more", "instructions": "You are dev.", "session": "s1"}, claimOptions{executor: "claude"})
	seen := e.call()
	got := args(seen)
	same(t, [2]any{got[len(got)-2:], seen["prompt"]}, [2]any{[]string{"--resume", "s1"}, "-more"})
	same(t, result["output"], object{"text": "answer to -more", "session": "s1"})
}

func TestAFailedClaudeTurnReportsWhyAndItsSession(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("d3", object{"prompt": "please fail"}, claimOptions{executor: "claude"}), object{
		"status": "failed", "error": "the model failed", "output": object{"text": "working on it", "session": "fresh-session"},
	})
}

func TestAHarnessThatCannotStartReportsWhatItPrinted(t *testing.T) {
	for _, executor := range []string{"codex", "claude", "copilot", "opencode"} {
		e := newEnv(t)
		same(t, e.attempt("d4", object{"prompt": "please unauthorized"}, claimOptions{executor: executor}),
			object{"status": "failed", "error": "Error: Invalid API key - please run /login"})
	}
}

func TestACancelledClaudeTurnKeepsItsSession(t *testing.T) {
	e := newEnv(t)
	e.huginn.cancelWhen = e.printed("d5", "working on it")
	same(t, e.attempt("d5", object{"prompt": "please hang"}, claimOptions{executor: "claude"}), object{
		"status": "failed", "error": "cancelled in Huginn", "output": object{"text": "working on it", "session": "fresh-session"},
	})
}

func TestARejectedClaudeTurnReportsWhenTheQuotaIsBack(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("d6", object{"prompt": "please limit"}, claimOptions{executor: "claude"})
	same(t, [2]any{result["status"], result["reason"]}, [2]any{"failed", "rate_limited"})
	if after := result["retry_after"].(float64); after < 590 || after > 600 {
		t.Fatal(after)
	}
}

func TestACopilotTurnSeesTheWorkerMCPAndNotTheAccountServers(t *testing.T) {
	e := newEnv(t)
	e.write("servers.json", object{"mcpServers": object{
		"muninn":            object{"source": "user", "enabled": true},
		"context7":          object{"source": "user", "enabled": true},
		"computer-use":      object{"source": "builtin", "enabled": false},
		"github-mcp-server": object{"source": "builtin", "enabled": true},
	}})
	e.keep = []string{"context7"}
	result := e.attempt("e1", object{"prompt": "fix it", "instructions": "You are dev."}, claimOptions{executor: "copilot"})
	seen := e.call()
	got := args(seen)
	same(t, got[:3], []string{"--output-format", "json", "--no-ask-user"})
	var config any
	_ = json.Unmarshal([]byte(got[slices.Index(got, "--additional-mcp-config")+1]), &config)
	same(t, config, object{"mcpServers": object{"huginn": object{
		"type": "http", "url": e.mcpURL(), "headers": object{"Authorization": "Bearer ${HUGINN_JOB_TOKEN}"}, "tools": []string{"*"},
	}}})
	var disabled []string
	for i, arg := range got {
		if arg == "--disable-mcp-server" {
			disabled = append(disabled, got[i+1])
		}
	}
	same(t, disabled, []string{"github-mcp-server", "muninn"})
	same(t, got[len(got)-1], "--allow-all-tools")
	same(t, seen["prompt"], fresh)
	same(t, [2]any{seen["token"], seen["home"]}, [2]any{"token-e1", e.path("copilot-home")})
	same(t, result, object{"status": "succeeded", "output": object{"text": "answer to " + fresh, "session": "fresh-session"}})
}

func TestACopilotTurnWithASessionResumesIt(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("e2", object{"prompt": "more", "session": "s1"}, claimOptions{executor: "copilot"})
	got := args(e.call())
	same(t, got[len(got)-1], "--resume=s1")
	same(t, result["output"], object{"text": "answer to more", "session": "s1"})
}

func TestAFailedCopilotTurnReportsItsError(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("e3", object{"prompt": "please fail"}, claimOptions{executor: "copilot"}), object{
		"status": "failed", "error": "Model is not available.", "output": object{"text": "working on it", "session": "fresh-session"},
	})
}

func TestAnOpencodeTurnSeesTheWorkerMCPAndNotTheAccountServers(t *testing.T) {
	e := newEnv(t)
	e.write("sources.json", []object{
		{"type": "document", "info": object{"mcp": object{"servers": object{"muninn": object{}}}}},
		{"type": "document", "info": object{"model": "x"}},
		{"type": "document", "info": object{"mcp": object{"servers": object{"context7": object{}, "linear": object{}}}}},
	})
	e.keep = []string{"context7"}
	result := e.attempt("f1", object{"prompt": "fix it", "instructions": "You are dev."}, claimOptions{executor: "opencode"})
	seen := e.call()
	same(t, args(seen), []string{"run", "--standalone", "--format", "json", "--auto"})
	var config any
	_ = json.Unmarshal([]byte(seen["config"].(string)), &config)
	same(t, config, object{"mcp": object{"servers": object{
		"huginn": object{"type": "remote", "url": e.mcpURL(), "oauth": false, "headers": object{"Authorization": "Bearer token-f1"}},
		"muninn": object{"disabled": true},
		"linear": object{"disabled": true},
	}}})
	same(t, seen["prompt"], fresh)
	same(t, result, object{"status": "succeeded", "output": object{"text": "answer to " + fresh, "session": "ses_fresh"}})
}

func TestAnOpencodeTurnWithASessionResumesIt(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("f2", object{"prompt": "more", "session": "s1"}, claimOptions{executor: "opencode"})
	got := args(e.call())
	same(t, got[len(got)-2:], []string{"--session", "s1"})
	same(t, result["output"], object{"text": "answer to more", "session": "s1"})
}

func TestAnOpencodeSessionThatCannotBeLookedUpIsStillContinued(t *testing.T) {
	e := newEnv(t)
	result := e.attempt("f4", object{"prompt": "more", "session": "unreadable"}, claimOptions{executor: "opencode"})
	same(t, result, object{"status": "succeeded", "output": object{"text": "answer to more", "session": "unreadable"}})
}

func TestAFailedOpencodeTurnReportsItsError(t *testing.T) {
	e := newEnv(t)
	same(t, e.attempt("f3", object{"prompt": "please fail"}, claimOptions{executor: "opencode"}), object{
		"status": "failed", "error": "Model unavailable", "output": object{"text": "working on it", "session": "ses_fresh"},
	})
}

// agyEnv gives agy a home whose config the test controls.
func agyEnv(t *testing.T) *env {
	e := newEnv(t)
	if err := os.MkdirAll(e.path("home", ".gemini", "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", e.path("home"))
	return e
}

func (e *env) folder(key string) string { return NewWorkspaces(e.path("ws"), time.Hour, nil).Path(key) }

func TestAnAgyTurnTalksACPAndHandsOverOnlyTheWorkerMCP(t *testing.T) {
	e := agyEnv(t)
	result := e.attempt("g1", object{"prompt": "fix it", "instructions": "You are dev."}, claimOptions{executor: "agy"})
	seen := e.call()
	same(t, args(seen), []string{"acp", "--dangerously-skip-permissions"})
	same(t, seen["client"], object{"fs": object{"readTextFile": false, "writeTextFile": false}, "terminal": false})
	acp := e.folder("run:run-g1")
	same(t, [3]any{seen["method"], seen["cwd"], seen["acp_cwd"]}, [3]any{"session/new", acp, acp})
	same(t, seen["servers"], []object{{
		"type": "http", "name": "huginn", "url": e.mcpURL(),
		"headers": []object{{"name": "Authorization", "value": "Bearer token-g1"}},
	}})
	same(t, seen["prompt"], fresh)
	same(t, result, object{"status": "succeeded", "output": object{"text": "working on itanswer to " + fresh, "session": "fresh-session"}})
	// NOTE: the token travels on stdin; the log keeps only what agy printed
	log, _ := os.ReadFile(e.path("state", "attempts", "g1.jsonl"))
	if strings.Contains(string(log), "token-g1") {
		t.Fatal("the token reached the log")
	}
}

func TestAnAgyTurnWithASessionLoadsItAndSkipsTheReplay(t *testing.T) {
	e := agyEnv(t)
	result := e.attempt("g2", object{"prompt": "more", "session": "s1"}, claimOptions{executor: "agy"})
	same(t, e.call()["method"], "session/load")
	same(t, result["output"], object{"text": "working on itanswer to more", "session": "s1"})
}

func TestAFailedAgyTurnReportsWhy(t *testing.T) {
	for word, reason := range map[string]string{
		"fail": "the model failed", "refuse": "agy stopped the turn: refusal", "quit": "agy ended before the turn finished",
	} {
		e := agyEnv(t)
		same(t, e.attempt("g3", object{"prompt": "please " + word}, claimOptions{executor: "agy"}), object{
			"status": "failed", "error": reason, "output": object{"text": "working on it", "session": "fresh-session"},
		})
	}
}

func TestAgyPermissionRequestsAreRejected(t *testing.T) {
	e := agyEnv(t)
	result := e.attempt("g5", object{"prompt": "ask"}, claimOptions{executor: "agy"})
	same(t, e.call()["permission"], object{"jsonrpc": "2.0", "id": 900, "result": object{"outcome": object{"outcome": "selected", "optionId": "no"}}})
	same(t, result["status"], "succeeded")
}

func TestACancelledAgyTurnKeepsItsSession(t *testing.T) {
	e := agyEnv(t)
	e.huginn.cancelWhen = e.printed("g6", "working on it")
	same(t, e.attempt("g6", object{"prompt": "please hang"}, claimOptions{executor: "agy"}), object{
		"status": "failed", "error": "cancelled in Huginn", "output": object{"text": "working on it", "session": "fresh-session"},
	})
}

func TestAgyRefusesAJobWhileItsConfigLoadsOtherMCPServers(t *testing.T) {
	e := agyEnv(t)
	data, _ := json.Marshal(object{"mcpServers": object{
		"muninn":   object{"command": "node", "disabled": false},
		"context7": object{"serverUrl": "https://context7.test"},
		"idle":     object{"serverUrl": "https://idle.test", "disabled": true},
	}})
	os.WriteFile(e.path("home", ".gemini", "config", "mcp_config.json"), data, 0o644)
	project := filepath.Join(e.folder("run:run-g7"), ".agents")
	os.MkdirAll(project, 0o755)
	os.WriteFile(filepath.Join(project, "mcp_config.json"), []byte(`{"mcpServers": {"linear": {}}}`), 0o644)
	e.keep = []string{"context7"}
	same(t, e.attempt("g7", object{"prompt": "hi"}, claimOptions{executor: "agy"}), object{
		"status": "failed",
		"error": "agy would give the job MCP servers 'muninn', 'linear', which no session can turn off: " +
			"disable them with `agy mcp disable` or keep them in keep_mcp_servers",
	})
	if e.called() {
		t.Fatal("agy ran with servers it could not turn off")
	}
}
