package harness

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
)

// codex's -c takes dotted bare keys only; it rejects quoted ones.
var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Codex runs `codex exec --json`, its account's MCP servers turned off one by one.
type Codex struct{ base }

func (c *Codex) Launch(ctx context.Context, turn Turn) (Launch, error) {
	env := c.env(turn)
	server := "mcp_servers." + c.executor.MCPServer
	argv := []string{
		c.executor.Command, "exec", "--json", "--skip-git-repo-check",
		"-c", server + ".url=" + quote(turn.WorkerMCP),
		"-c", server + ".bearer_token_env_var=" + quote(JobCredentialEnv),
	}
	if !c.executor.AccountConnectors {
		// NOTE: ChatGPT's connectors and plugins come with the login, not mcp list
		argv = append(argv, "--disable", "apps", "--disable", "plugins")
	}
	names, err := c.accountServers(ctx, turn, env)
	if err != nil {
		return Launch{}, err
	}
	for _, name := range names {
		argv = append(argv, "-c", "mcp_servers."+name+".enabled=false")
	}
	argv = append(argv, c.executor.Args...)
	if turn.Session != "" {
		argv = append(argv, "resume", turn.Session)
	}
	// NOTE: `-` reads the whole prompt from stdin; an argument is capped at 128 KiB
	return Launch{append(argv, "-"), environ(env)}, nil
}

// accountServers answers the enabled MCP servers a job would inherit and must not see.
func (c *Codex) accountServers(ctx context.Context, turn Turn, env map[string]string) ([]string, error) {
	listed, err := c.listJSON(ctx, turn, env, "mcp", "list", "--json")
	if err != nil {
		return nil, err
	}
	servers, ok := listed.([]any)
	if !ok {
		return nil, fail("codex mcp list printed no list")
	}
	var names []string
	for _, entry := range servers {
		server := object(entry)
		name, ok := str(server["name"])
		if server == nil || !ok {
			return nil, fail("codex mcp list printed a server without a name")
		}
		if server["enabled"] == false || c.executor.Kept(name) {
			continue
		}
		if !bareKey.MatchString(name) {
			return nil, fail("MCP server '%s' cannot be turned off; rename it or keep it", name)
		}
		names = append(names, name)
	}
	return names, nil
}

func (c *Codex) Line(line string) []Event {
	found := parse(line)
	if found == nil {
		// NOTE: codex says so as text, before it opens the thread
		if c.outcome.Session == "" && strings.Contains(line, "no rollout found for ") {
			c.outcome.lost(line)
		}
		c.print(line)
		return nil
	}
	item := object(found["item"])
	kind, _ := str(found["type"])
	switch kind {
	case "thread.started":
		if thread, ok := str(found["thread_id"]); ok {
			c.outcome.Session = thread
		}
	case "turn.completed":
		c.outcome.answered()
	case "turn.failed":
		c.outcome.Failure = text(object(found["error"])["message"], "the turn failed")
	case "error":
		c.outcome.LastError = text(found["message"], "codex reported an error")
	}
	if item == nil {
		return nil
	}
	switch itemKind, _ := str(item["type"]); itemKind {
	case "agent_message":
		if kind != "item.completed" {
			return nil
		}
		c.outcome.Text = text(item["text"], "")
		return said(c.outcome.Text)
	case "reasoning", "todo_list":
		return nil
	default:
		name := text(item["tool"], itemKind)
		switch kind {
		case "item.started":
			return tool(name, "started")
		case "item.completed":
			if item["status"] == "failed" {
				return tool(name, "failed")
			}
			return tool(name, "finished")
		}
	}
	return nil
}

// quote writes a TOML basic string; JSON's string syntax is one.
func quote(s string) string {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s)
	return strings.TrimSuffix(out.String(), "\n")
}
