// Fake stands in for every harness CLI; its file name says which, and the prompt's last
// word picks what the turn does.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var args = os.Args[1:]

func main() {
	if len(args) > 0 && args[0] == "__sleep" {
		if len(args) > 1 {
			os.WriteFile(args[1], fmt.Append(nil, os.Getpid()), 0o644)
		}
		time.Sleep(30 * time.Second)
		return
	}
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	switch name {
	case "codex":
		codex()
	case "claude":
		claude()
	case "copilot":
		copilot()
	case "opencode":
		opencode()
	case "agy":
		agy()
	default:
		fmt.Fprintln(os.Stderr, "no fake for", name)
		os.Exit(2)
	}
}

func record(name string) string { return filepath.Join(os.Getenv("FAKE_RECORD"), name) }

func save(call map[string]any) {
	data, _ := json.Marshal(call)
	if err := os.WriteFile(record("call.json"), data, 0o644); err != nil {
		panic(err)
	}
}

// listing prints the recorded file, or the fallback, for a harness's own listing command.
func listing(file, fallback string) {
	if _, err := os.Stat(record("listing.fail")); err == nil {
		fmt.Fprintf(os.Stderr, "%s cannot list %s", os.Getenv("HUGINN_JOB_TOKEN"), strings.Repeat("y", 480))
		os.Exit(1)
	}
	if _, err := os.Stat(record("listing.hang")); err == nil {
		time.Sleep(60 * time.Second)
	}
	if data, err := os.ReadFile(record(file)); err == nil {
		os.Stdout.Write(data)
		fmt.Println()
	} else {
		fmt.Println(fallback)
	}
	os.Exit(0)
}

func emit(event map[string]any) {
	data, _ := json.Marshal(event)
	os.Stdout.Write(append(data, '\n'))
}

func last(prompt string) string {
	fields := strings.Fields(prompt)
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

func after(flag, fallback string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return fallback
}

func call(prompt string, extra map[string]any) {
	cwd, _ := os.Getwd()
	seen := map[string]any{"cwd": cwd, "args": args, "prompt": prompt, "token": env("HUGINN_JOB_TOKEN")}
	for k, v := range extra {
		seen[k] = v
	}
	save(seen)
}

// env is a variable's value, or nil when it is not set.
func env(name string) any {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return nil
}

// unauthorized says as text, before any session, that the login is gone.
func unauthorized(mode string) {
	if mode == "unauthorized" {
		fmt.Printf("checking for updates\nquota %s\n", os.Getenv("HUGINN_JOB_TOKEN"))
		fmt.Println("Error: Invalid API key - please run /login")
		os.Exit(1)
	}
}

func stdin() string {
	data, _ := io.ReadAll(os.Stdin)
	return string(data)
}

func codex() {
	if len(args) >= 3 && slices.Equal(args[:3], []string{"mcp", "list", "--json"}) {
		listing("servers.json", "[]")
	}
	prompt := ""
	if args[len(args)-1] == "-" {
		prompt = stdin()
	}
	session := after("resume", "fresh-session")
	call(prompt, map[string]any{"home": env("CODEX_HOME")})
	mode := last(prompt)
	unauthorized(mode)
	if mode == "crop" {
		fmt.Println("error " + strings.Repeat("x", 485) + os.Getenv("HUGINN_JOB_TOKEN") + strings.Repeat("z", 9000))
		os.Exit(1)
	}
	turns, _ := os.OpenFile(record("turns.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	fmt.Fprintln(turns, mode)
	turns.Close()
	if session == "gone" || mode == "forget" {
		fmt.Fprintf(os.Stderr, "Error: thread/resume: thread/resume failed: no rollout found for thread id %s (code -32600)\n", session)
		if mode == "stay" {
			stay()
		}
		os.Exit(1)
	}
	if mode == "name" {
		session = "id-" + os.Getenv("HUGINN_JOB_TOKEN")
	}
	emit(map[string]any{"type": "thread.started", "thread_id": session})
	message := func(text string) {
		emit(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": text}})
	}
	failed := func(text string) {
		emit(map[string]any{"type": "turn.failed", "error": map[string]any{"message": text}})
		os.Exit(1)
	}
	switch mode {
	case "hang":
		time.Sleep(60 * time.Second)
	case "drop":
		message("working on it")
		return
	case "fail":
		emit(map[string]any{"type": "error", "message": "model refused"})
		failed("the model failed")
	case "leak":
		failed("refused " + os.Getenv("HUGINN_JOB_TOKEN") + " runner-key for: " + prompt)
	case "escape":
		text, _ := json.Marshal(os.Getenv("HUGINN_JOB_TOKEN"))
		fmt.Printf(`{"type": "turn.failed", "error": {"message": %s}}`+"\n", strings.ReplaceAll(string(text), "-", `\u002d`))
		os.Exit(1)
	case "slow":
		time.Sleep(500 * time.Millisecond)
	case "tool":
		item := map[string]any{"id": "item_1", "type": "command_execution", "status": "in_progress"}
		emit(map[string]any{"type": "item.started", "item": item})
		item["status"] = "completed"
		emit(map[string]any{"type": "item.completed", "item": item})
	case "limit":
		failed("You've hit your usage limit. Upgrade or try again in 2 hours.")
	case "linger":
		// NOTE: a background process that keeps the turn's output open after it ends
		self, _ := os.Executable()
		child := exec.Command(self, "__sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			panic(err)
		}
		os.WriteFile(record("linger.pid"), fmt.Appendf(nil, "%d", child.Process.Pid), 0o644)
	case "detach":
		command(`"$0" __sleep & echo $! > "$1"`, os.Stdout)
	case "daemon":
		command(`setsid "$0" __sleep "$1" & until [ -s "$1" ]; do sleep 0.01; done`, nil)
	case "busy":
		command(`echo $$ > "$1"; exec "$0" __sleep`, nil)
	case "vanish":
		cwd, _ := os.Getwd()
		os.RemoveAll(cwd)
	case "locked":
		os.MkdirAll("outbox", 0o755)
		os.WriteFile("outbox/secret.txt", []byte("no"), 0o644)
		os.Chmod("outbox/secret.txt", 0)
	case "verbose":
		failed("start " + strings.Repeat("x", 5000) + " end")
	case "make":
		os.MkdirAll("outbox/charts", 0o755)
		os.WriteFile("outbox/報告.md", []byte("# done"), 0o644)
		os.WriteFile("outbox/charts/a.png", []byte("png"), 0o644)
	case "read":
		files := map[string]string{}
		entries, _ := os.ReadDir("inputs")
		for _, entry := range entries {
			data, _ := os.ReadFile(filepath.Join("inputs", entry.Name()))
			files[entry.Name()] = string(data)
		}
		data, _ := json.Marshal(files)
		message(string(data))
		emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})
		return
	case "big":
		message(strings.Repeat("y", 200_000))
		emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})
		return
	case "nul":
		message("one\x00two")
		emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})
		return
	case "warn":
		emit(map[string]any{"type": "error", "message": "metadata missing, using fallback"})
	}
	message("answer to " + prompt)
	emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})
	if mode == "stay" {
		stay()
	}
}

// command runs a shell command as claude does, in a session of its own, and records a pid.
func command(line string, output io.Writer) {
	self, _ := os.Executable()
	shell := exec.Command("setsid", "sh", "-c", line, self, record("linger.pid"))
	shell.Stdout = output
	if err := shell.Run(); err != nil {
		panic(err)
	}
}

// stay keeps the harness running after its answer, as background work does.
func stay() {
	os.WriteFile(record("stayed"), nil, 0o644)
	time.Sleep(60 * time.Second)
}

func claude() {
	prompt := stdin()
	session := after("--resume", "fresh-session")
	call(prompt, map[string]any{"home": env("CLAUDE_CONFIG_DIR"), "connectors": env("ENABLE_CLAUDEAI_MCP_SERVERS")})
	mode := last(prompt)
	unauthorized(mode)
	if session == "gone" {
		why := "No conversation found with session ID: " + session
		fmt.Println(why)
		emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "session_id": session,
			"errors": []any{why}, "startup_failure_reason": "resume_target_not_found"})
		os.Exit(1)
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": session, "mcp_servers": []any{}})
	text := map[string]any{"type": "text", "text": "working on it"}
	emit(map[string]any{"type": "assistant", "session_id": session, "message": map[string]any{"content": []any{text}}})
	result := func(fields map[string]any) {
		fields["type"], fields["session_id"] = "result", session
		emit(fields)
	}
	switch mode {
	case "hang":
		time.Sleep(60 * time.Second)
	case "drop":
		return
	case "limit":
		info := map[string]any{"status": "rejected", "resetsAt": time.Now().Unix() + 600}
		emit(map[string]any{"type": "rate_limit_event", "rate_limit_info": info, "session_id": session})
		result(map[string]any{"subtype": "error_during_execution", "is_error": true, "result": "You've hit your limit"})
		os.Exit(1)
	case "fail":
		result(map[string]any{"subtype": "error_during_execution", "is_error": true, "errors": []any{"the model failed"}})
		os.Exit(1)
	}
	result(map[string]any{"subtype": "success", "is_error": false, "result": "answer to " + prompt})
	if mode == "leak" {
		result(map[string]any{"is_error": true, "result": "refused " + os.Getenv("HUGINN_JOB_TOKEN")})
		os.Exit(1)
	}
	if mode == "relapse" {
		// NOTE: background work that ends wakes claude for another turn, which fails here
		info := map[string]any{"status": "rejected", "resetsAt": time.Now().Unix() + 600}
		emit(map[string]any{"type": "rate_limit_event", "rate_limit_info": info, "session_id": session})
		result(map[string]any{"subtype": "error_during_execution", "is_error": true, "result": "You've hit your limit"})
		os.Exit(1)
	}
	if mode == "stay" {
		// NOTE: background work that ends wakes claude for another turn, cut short here
		text["text"] = "looking at what came back"
		emit(map[string]any{"type": "assistant", "session_id": session, "message": map[string]any{"content": []any{text}}})
		stay()
	}
}

func copilot() {
	if len(args) >= 3 && slices.Equal(args[:3], []string{"mcp", "list", "--json"}) {
		listing("servers.json", `{"mcpServers": {}}`)
	}
	prompt := stdin()
	session := "fresh-session"
	for _, arg := range args {
		if resumed, ok := strings.CutPrefix(arg, "--resume="); ok {
			session = resumed
		}
	}
	call(prompt, map[string]any{"home": env("COPILOT_HOME")})
	unauthorized(last(prompt))
	if session == "gone" {
		fmt.Printf("Error: No session, task, or name matched '%s'.\n\nTo resume by name:  copilot --resume=<name>\n", session)
		os.Exit(1)
	}
	data := func(kind string, fields map[string]any) { emit(map[string]any{"type": kind, "data": fields}) }
	data("session.start", map[string]any{"sessionId": session})
	data("assistant.message", map[string]any{"content": "", "toolRequests": []any{map[string]any{"name": "view"}}})
	data("assistant.message", map[string]any{"content": "working on it"})
	switch last(prompt) {
	case "hang":
		time.Sleep(60 * time.Second)
	case "fail":
		data("session.error", map[string]any{"message": "Model is not available."})
		emit(map[string]any{"type": "result", "sessionId": session, "exitCode": 1})
		os.Exit(1)
	}
	data("assistant.message", map[string]any{"content": "answer to " + prompt})
	emit(map[string]any{"type": "result", "sessionId": session, "exitCode": 0})
}

func opencode() {
	if len(args) >= 2 && slices.Equal(args[:2], []string{"debug", "config"}) {
		listing("sources.json", "[]")
	}
	if len(args) >= 3 && slices.Equal(args[:2], []string{"session", "export"}) {
		switch args[2] {
		case "gone":
			fmt.Fprintln(os.Stderr, "Session not found: gone")
			os.Exit(1)
		case "stuck":
			time.Sleep(60 * time.Second)
		case "unreadable":
			fmt.Fprintln(os.Stderr, "Standalone server exited before reporting readiness")
			os.Exit(1)
		}
		listing("session.json", "{}")
	}
	prompt := stdin()
	session := after("--session", "ses_fresh")
	call(prompt, map[string]any{"config": env("OPENCODE_CONFIG_CONTENT")})
	unauthorized(last(prompt))
	event := func(kind string, fields map[string]any) {
		fields["type"], fields["sessionID"] = kind, session
		emit(fields)
	}
	text := func(message, value string) {
		event("text", map[string]any{"part": map[string]any{"type": "text", "messageID": message, "text": value}})
	}
	if last(prompt) == "recover" {
		event("error", map[string]any{"error": map[string]any{"message": "retrying"}})
		event("step_finish", map[string]any{"part": map[string]any{"type": "step-finish", "reason": "stop"}})
		return
	}
	if last(prompt) == "drop" {
		event("error", map[string]any{"error": map[string]any{"message": "Model unavailable"}})
		return
	}
	text("m1", "working on it")
	switch last(prompt) {
	case "split":
		token := os.Getenv("HUGINN_JOB_TOKEN")
		text("m2", token[:4])
		text("m2", token[4:])
		return
	case "hang":
		time.Sleep(60 * time.Second)
	case "fail":
		event("error", map[string]any{"error": map[string]any{"type": "provider.no-route", "message": "Model unavailable"}})
		os.Exit(1)
	}
	text("m2", "answer ")
	text("m2", "to "+prompt)
	event("step_finish", map[string]any{"part": map[string]any{"type": "step-finish", "reason": "stop"}})
}

func agy() {
	cwd, _ := os.Getwd()
	seen := map[string]any{"cwd": cwd, "args": args, "token": env("HUGINN_JOB_TOKEN")}
	session := "fresh-session"
	send := func(message map[string]any) {
		message["jsonrpc"] = "2.0"
		emit(message)
	}
	chunk := func(text string) {
		update := map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}}
		send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": session, "update": update}})
	}
	fmt.Println("agy acp starting")
	input := bufio.NewReader(os.Stdin)
	readLine := func() (map[string]any, bool) {
		line, err := input.ReadString('\n')
		if line == "" && err != nil {
			return nil, false
		}
		var message map[string]any
		if json.Unmarshal([]byte(line), &message) != nil {
			panic("not JSON: " + line)
		}
		return message, true
	}
	for {
		message, ok := readLine()
		if !ok {
			return
		}
		id := message["id"]
		params, _ := message["params"].(map[string]any)
		switch message["method"] {
		case "initialize":
			seen["client"] = params["clientCapabilities"]
			send(map[string]any{"id": id, "result": map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true}}})
		case "session/new", "session/load":
			seen["method"], seen["acp_cwd"], seen["servers"] = message["method"], params["cwd"], params["mcpServers"]
			save(seen)
			if params["sessionId"] == "gone" {
				send(map[string]any{"id": id, "error": map[string]any{"code": -32002, "message": "Session not found: gone"}})
				continue
			}
			if loaded, ok := params["sessionId"].(string); ok {
				session = loaded
			}
			if message["method"] == "session/load" {
				chunk("an old answer")
			}
			send(map[string]any{"id": id, "result": map[string]any{"sessionId": session}})
		case "session/prompt":
			text := params["prompt"].([]any)[0].(map[string]any)["text"].(string)
			seen["prompt"] = text
			save(seen)
			chunk("working on it")
			switch last(text) {
			case "hang":
				time.Sleep(60 * time.Second)
			case "name":
				update := map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t", "title": "curl " + os.Getenv("HUGINN_JOB_TOKEN")}
				send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": session, "update": update}})
			case "quit":
				os.Exit(3)
			case "fail":
				send(map[string]any{"id": id, "error": map[string]any{"code": -32000, "message": "the model failed"}})
				continue
			case "refuse":
				send(map[string]any{"id": id, "result": map[string]any{"stopReason": "refusal"}})
				continue
			case "ask":
				options := []any{
					map[string]any{"optionId": "yes", "kind": "allow_once", "name": "Allow"},
					map[string]any{"optionId": "no", "kind": "reject_once", "name": "Reject"},
				}
				send(map[string]any{"id": 900, "method": "session/request_permission",
					"params": map[string]any{"sessionId": session, "options": options, "toolCall": map[string]any{}}})
				seen["permission"], _ = readLine()
				save(seen)
			}
			chunk("answer ")
			chunk("to " + text)
			send(map[string]any{"id": id, "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}
