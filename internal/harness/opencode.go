package harness

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

const opencodeConfigEnv = "OPENCODE_CONFIG_CONTENT"

// Opencode runs `opencode run` on a private server, under one more config layer of its own.
type Opencode struct {
	base
	// A message streams as several parts; the answer is the last message's.
	message any
	answer  strings.Builder
}

func (o *Opencode) Launch(ctx context.Context, turn Turn) (Launch, error) {
	env := o.env(turn)
	servers := map[string]any{
		o.executor.MCPServer: map[string]any{
			"type":  "remote",
			"url":   turn.WorkerMCP,
			"oauth": false,
			// NOTE: opencode blanks {env:...} names with TOKEN, SECRET or KEY in them;
			// the variable stays as private as the token's own variable
			"headers": map[string]string{"Authorization": "Bearer " + turn.Token},
		},
	}
	names, err := o.accountServers(ctx, turn, env)
	if err != nil {
		return Launch{}, err
	}
	for _, name := range names {
		servers[name] = map[string]any{"disabled": true}
	}
	if err := o.refuseLostSession(ctx, turn, env); err != nil {
		return Launch{}, err
	}
	config, err := json.Marshal(map[string]any{"mcp": map[string]any{"servers": servers}})
	if err != nil {
		return Launch{}, err
	}
	// NOTE: this layer sits above every config file opencode reads
	env[opencodeConfigEnv] = string(config)
	// NOTE: a private server, so this config applies and dies with the attempt
	argv := append([]string{o.executor.Command, "run", "--standalone", "--format", "json"}, o.executor.Args...)
	if turn.Session != "" {
		argv = append(argv, "--session", turn.Session)
	}
	return Launch{argv, environ(env)}, nil
}

// refuseLostSession fails a turn whose session opencode would replace with an empty one.
func (o *Opencode) refuseLostSession(ctx context.Context, turn Turn, env map[string]string) error {
	if turn.Session == "" {
		return nil
	}
	// NOTE: --sanitize leaves the transcript out, which may be large
	_, err := o.listJSON(ctx, turn, env, "session", "export", turn.Session, "--sanitize", "--standalone")
	gone := "Session not found: " + turn.Session
	// NOTE: any other error says nothing of the session, and the turn itself will show it
	if err != nil && strings.Contains(err.Error(), gone) {
		return &Error{Message: gone, SessionLost: true}
	}
	return nil
}

// accountServers answers the MCP servers any config source of the account or project defines.
func (o *Opencode) accountServers(ctx context.Context, turn Turn, env map[string]string) ([]string, error) {
	listed, err := o.listJSON(ctx, turn, env, "debug", "config", "--standalone")
	if err != nil {
		return nil, err
	}
	sources, ok := listed.([]any)
	if !ok {
		return nil, fail("opencode debug config printed no list")
	}
	var names []string
	for _, source := range sources {
		servers := object(object(object(object(source)["info"])["mcp"])["servers"])
		for name := range servers {
			if !o.executor.Kept(name) && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

func (o *Opencode) Line(line string) []Event {
	found := parse(line)
	if found == nil {
		o.print(line)
		return nil
	}
	if session, ok := str(found["sessionID"]); ok && session != "" {
		o.outcome.Session = session
	}
	part := object(found["part"])
	switch kind, _ := str(found["type"]); kind {
	case "text":
		written, ok := str(part["text"])
		if part == nil || !ok {
			return nil
		}
		if part["messageID"] != o.message {
			o.message = part["messageID"]
			o.answer.Reset()
		}
		o.answer.WriteString(written)
		o.outcome.Text = o.answer.String()
		return said(written)
	case "tool_use":
		// NOTE: opencode tells of a tool once, when it is done
		if part == nil {
			return nil
		}
		if object(part["state"])["status"] == "error" {
			return tool(text(part["tool"], ""), "failed")
		}
		return tool(text(part["tool"], ""), "finished")
	case "step_finish":
		if part["reason"] == "stop" {
			o.outcome.LastError = ""
		}
	case "error":
		o.outcome.LastError = text(object(found["error"])["message"], "opencode reported an error")
	}
	return nil
}
