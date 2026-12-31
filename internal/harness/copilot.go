package harness

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// Copilot runs `copilot --output-format json`, its account's MCP servers turned off by name.
type Copilot struct{ base }

func (c *Copilot) Launch(ctx context.Context, turn Turn) (Launch, error) {
	env := c.env(turn)
	server := map[string]any{
		"type": "http",
		"url":  turn.WorkerMCP,
		// NOTE: copilot expands the variable itself, so the token stays out of argv
		"headers": map[string]string{"Authorization": "Bearer ${" + JobCredentialEnv + "}"},
		"tools":   []string{"*"},
	}
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{c.executor.MCPServer: server}})
	if err != nil {
		return Launch{}, err
	}
	argv := []string{
		c.executor.Command, "--output-format", "json",
		// NOTE: nobody answers a question form in a job
		"--no-ask-user",
		"--additional-mcp-config", string(config),
	}
	names, err := c.accountServers(ctx, turn, env)
	if err != nil {
		return Launch{}, err
	}
	for _, name := range names {
		argv = append(argv, "--disable-mcp-server", name)
	}
	argv = append(argv, c.executor.Args...)
	if turn.Session != "" {
		// NOTE: with `=`, since a bare --resume opens the most recent session
		argv = append(argv, "--resume="+turn.Session)
	}
	return Launch{argv, environ(env)}, nil
}

// accountServers answers the enabled MCP servers a job would inherit, built-in ones included.
func (c *Copilot) accountServers(ctx context.Context, turn Turn, env map[string]string) ([]string, error) {
	listed, err := c.listJSON(ctx, turn, env, "mcp", "list", "--json")
	if err != nil {
		return nil, err
	}
	servers, ok := object(listed)["mcpServers"].(map[string]any)
	if !ok {
		return nil, fail("copilot mcp list printed no mcpServers")
	}
	var names []string
	for name, server := range servers {
		if object(server)["enabled"] == false || c.executor.Kept(name) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

func (c *Copilot) Line(line string) []Event {
	found := parse(line)
	if found == nil {
		// NOTE: copilot says so as text, before it opens the session
		if c.outcome.Session == "" && strings.HasPrefix(line, "Error: No session, task, or name matched ") {
			c.outcome.lost(line)
		}
		c.print(line)
		return nil
	}
	data := object(found["data"])
	switch kind, _ := str(found["type"]); kind {
	case "session.start":
		if session, ok := str(data["sessionId"]); ok {
			c.outcome.Session = session
		}
	case "assistant.message":
		// NOTE: a message that only requests tools carries no text
		if content, ok := str(data["content"]); ok && content != "" {
			c.outcome.Text = content
		}
		if data != nil {
			return said(text(data["content"], ""))
		}
	case "tool.execution_start":
		name := text(data["toolName"], "")
		c.tools[text(data["toolCallId"], "")] = name
		return tool(name, "started")
	case "tool.execution_complete":
		id := text(data["toolCallId"], "")
		name := c.tools[id]
		delete(c.tools, id)
		if data["success"] == true {
			return tool(name, "finished")
		}
		return tool(name, "failed")
	case "session.error":
		c.outcome.LastError = text(data["message"], "copilot reported an error")
	case "result":
		if session, ok := str(found["sessionId"]); ok {
			c.outcome.Session = session
		}
		if found["exitCode"] == 0.0 {
			c.outcome.answered()
		}
	}
	return nil
}
