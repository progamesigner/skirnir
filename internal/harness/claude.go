package harness

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Claude runs `claude -p --output-format stream-json`, with only Huginn's MCP server.
type Claude struct {
	base
	// How many background tasks it said are open.
	background int
}

func (c *Claude) Launch(_ context.Context, turn Turn) (Launch, error) {
	env := c.env(turn)
	if !c.executor.AccountConnectors {
		// NOTE: --strict-mcp-config skips config files; this skips claude.ai's connectors
		env["ENABLE_CLAUDEAI_MCP_SERVERS"] = "false"
	}
	server := map[string]any{
		"type": "http",
		"url":  turn.WorkerMCP,
		// NOTE: claude expands the variable itself, so the token stays out of argv
		"headers": map[string]string{"Authorization": "Bearer ${" + JobCredentialEnv + "}"},
	}
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{c.executor.MCPServer: server}})
	if err != nil {
		return Launch{}, err
	}
	argv := []string{
		c.executor.Command, "-p", "--output-format", "stream-json", "--verbose",
		"--mcp-config", string(config),
		// NOTE: also ends --mcp-config's list of values
		"--strict-mcp-config",
	}
	argv = append(argv, c.executor.Args...)
	if turn.Session != "" {
		argv = append(argv, "--resume", turn.Session)
	}
	return Launch{argv, environ(env)}, nil
}

func (c *Claude) Line(line string) []Event {
	var decoded any
	if json.Unmarshal([]byte(line), &decoded) != nil {
		// NOTE: claude prints why it could not start, such as a lost login, as text
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			c.outcome.LastError = trimmed
		}
		return nil
	}
	event := object(decoded)
	if event == nil {
		return nil
	}
	if session, ok := str(event["session_id"]); ok && session != "" {
		c.outcome.Session = session
	}
	kind, _ := str(event["type"])
	// NOTE: tool results come back in user messages, the answer in assistant ones
	events := c.blocks(list(object(event["message"])["content"]), kind == "assistant")
	switch kind {
	case "system":
		if event["subtype"] == "background_tasks_changed" {
			c.background = len(list(event["tasks"]))
		}
	case "assistant":
		c.outcome.Unfinished = c.outcome.Answer != nil
	case "rate_limit_event":
		info := object(event["rate_limit_info"])
		if info["status"] == "rejected" {
			c.outcome.RateLimited = true
			if resets, ok := info["resetsAt"].(float64); ok {
				wait := Rest(resets - float64(time.Now().UnixNano())/1e9)
				c.outcome.RetryAfter = &wait
			}
		}
	case "result":
		if event["is_error"] != true {
			if result, ok := str(event["result"]); ok {
				c.outcome.Text = result
			}
			c.outcome.answered()
			// NOTE: judged now, for claude ends its tasks and reports none once told to stop
			c.outcome.Unfinished = c.background > 0
			return events
		}
		c.outcome.Unfinished = c.outcome.Answer != nil
		detail := event["result"]
		if errors := list(event["errors"]); len(errors) > 0 {
			parts := make([]string, len(errors))
			for i, e := range errors {
				parts[i] = text(e, "")
			}
			detail = strings.Join(parts, "; ")
		}
		c.outcome.Failure = text(detail, text(event["subtype"], "the turn failed"))
		c.outcome.SessionLost = event["startup_failure_reason"] == "resume_target_not_found"
	}
	return events
}

func (c *Claude) blocks(content []any, answer bool) []Event {
	var events []Event
	var texts []string
	for _, entry := range content {
		block := object(entry)
		switch kind, _ := str(block["type"]); kind {
		case "text":
			written := text(block["text"], "")
			texts = append(texts, written)
			events = append(events, said(written)...)
		case "tool_use":
			name := text(block["name"], "")
			c.tools[text(block["id"], "")] = name
			events = append(events, tool(name, "started")...)
		case "tool_result":
			id := text(block["tool_use_id"], "")
			name := c.tools[id]
			delete(c.tools, id)
			phase := "finished"
			if block["is_error"] == true {
				phase = "failed"
			}
			events = append(events, tool(name, phase)...)
		}
	}
	if answer && len(texts) > 0 {
		c.outcome.Text = strings.Join(texts, "\n")
	}
	return events
}
