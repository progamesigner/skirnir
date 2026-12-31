package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/progamesigner/skirnir/internal/proc"
)

const acpVersion = 1

// notFound is ACP's error code for something the agent does not have.
const notFound = -32002.0

// errEnded says agy answered a request with an error or closed its output.
var errEnded = errors.New("agy ended the conversation")

// Agy holds one Agent Client Protocol conversation with `agy acp` on stdin and stdout.
type Agy struct {
	base
	// agy answers initialize, then session/new or session/load, then the prompt.
	answers int
	// A loaded session replays its history before agy answers session/load.
	replaying bool
	finished  bool
	answer    strings.Builder
}

func (a *Agy) Listens() bool { return true }

func (a *Agy) Launch(_ context.Context, turn Turn) (Launch, error) {
	a.replaying = turn.Session != ""
	env := a.env(turn)
	account := a.executor.HomePath(env["HOME"])
	if err := a.refuseAccountServers(turn, env, account); err != nil {
		return Launch{}, err
	}
	argv := []string{a.executor.Command, "acp"}
	if account != "" {
		argv = append(argv, a.executor.Kind().HomeFlag, account)
	}
	return Launch{append(argv, a.executor.Args...), environ(env)}, nil
}

// refuseAccountServers fails a job that agy would hand MCP servers no session can turn off.
func (a *Agy) refuseAccountServers(turn Turn, env map[string]string, account string) error {
	if account == "" {
		home := env["HOME"]
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		account = filepath.Join(home, ".gemini")
	}
	var names []string
	// NOTE: in the order agy reads them, each file's names sorted
	for _, place := range [][2]string{
		{account, "config/mcp_config.json"},
		{turn.Cwd, ".agents/mcp_config.json"},
	} {
		data, err := readConfig(place[0], place[1], turn.As)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var listed any
		if err == nil {
			err = json.Unmarshal(data, &listed)
		}
		if err != nil {
			return fail("%s cannot be read: %v", filepath.Join(place[0], place[1]), err)
		}
		servers := object(object(listed)["mcpServers"])
		for _, name := range slices.Sorted(maps.Keys(servers)) {
			off := object(servers[name])["disabled"] == true
			if !off && !a.executor.Kept(name) && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = "'" + name + "'"
	}
	return fail("agy would give the job MCP servers %s, which no session can turn off: "+
		"disable them with `agy mcp disable` or keep them in keep_mcp_servers", strings.Join(quoted, ", "))
}

// Converse opens or loads the session with Huginn's MCP server and runs the prompt in it.
func (a *Agy) Converse(ctx context.Context, stdin io.Writer, turn Turn, inbox <-chan string) error {
	conversation := acp{stdin: stdin, inbox: inbox}
	servers := []any{map[string]any{
		"type": "http",
		"name": a.executor.MCPServer,
		"url":  turn.WorkerMCP,
		// NOTE: stdin carries the token, so it is in neither argv nor the log
		"headers": []any{map[string]string{"name": "Authorization", "value": "Bearer " + turn.Token}},
	}}
	session := turn.Session
	err := func() error {
		_, err := conversation.request(ctx, "initialize", map[string]any{
			"protocolVersion": acpVersion,
			// NOTE: agy keeps its own file and terminal tools; none are lent
			"clientCapabilities": map[string]any{
				"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
				"terminal": false,
			},
		})
		if err != nil {
			return err
		}
		if session == "" {
			opened, err := conversation.request(ctx, "session/new",
				map[string]any{"cwd": turn.Cwd, "mcpServers": servers})
			if err != nil {
				return err
			}
			session = text(opened["sessionId"], "")
		} else if _, err := conversation.request(ctx, "session/load",
			map[string]any{"sessionId": session, "cwd": turn.Cwd, "mcpServers": servers}); err != nil {
			return err
		}
		prompt := []any{map[string]string{"type": "text", "text": turn.Prompt}}
		_, err = conversation.request(ctx, "session/prompt", map[string]any{"sessionId": session, "prompt": prompt})
		return err
	}()
	// NOTE: the outcome tells why agy answered with an error or stopped
	if errors.Is(err, errEnded) {
		return nil
	}
	return err
}

type acp struct {
	stdin io.Writer
	inbox <-chan string
	id    int
}

func (c *acp) send(message map[string]any) error {
	message["jsonrpc"] = "2.0"
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *acp) request(ctx context.Context, method string, params map[string]any) (map[string]any, error) {
	c.id++
	id := float64(c.id)
	if err := c.send(map[string]any{"id": c.id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case line, ok := <-c.inbox:
			if !ok {
				return nil, errEnded
			}
			message := parse(line)
			if message == nil {
				continue
			}
			_, isRequest := message["method"]
			if message["id"] == id && !isRequest {
				if _, failed := message["error"]; failed {
					return nil, errEnded
				}
				return object(message["result"]), nil
			}
			if _, hasID := message["id"]; hasID && isRequest {
				answer := answer(message)
				answer["id"] = message["id"]
				if err := c.send(answer); err != nil {
					return nil, err
				}
			}
		}
	}
}

// answer answers a request agy made; nobody is there to approve anything.
func answer(message map[string]any) map[string]any {
	method := text(message["method"], "")
	if method == "session/request_permission" {
		for _, entry := range list(object(message["params"])["options"]) {
			option := object(entry)
			if option["kind"] == "reject_once" {
				outcome := map[string]any{"outcome": "selected", "optionId": option["optionId"]}
				return map[string]any{"result": map[string]any{"outcome": outcome}}
			}
		}
		return map[string]any{"result": map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}}
	}
	return map[string]any{"error": map[string]any{"code": -32601, "message": method + " is not offered"}}
}

func (a *Agy) Line(line string) []Event {
	message := parse(line)
	if message == nil {
		return nil
	}
	_, isRequest := message["method"]
	if _, hasID := message["id"]; hasID && !isRequest {
		a.answers++
		a.replaying = a.replaying && a.answers < 2
	}
	result, failure := object(message["result"]), object(message["error"])
	params := object(message["params"])
	switch {
	case !isRequest && result != nil:
		if session, ok := str(result["sessionId"]); ok && session != "" {
			a.outcome.Session = session
		}
		if reason, ok := result["stopReason"]; ok {
			a.finished = true
			if reason != "end_turn" {
				a.outcome.Failure = "agy stopped the turn: " + text(reason, "")
			} else {
				a.outcome.Answer = new(a.answer.String())
			}
		} else {
			// NOTE: a loaded session replays its history before this answer
			a.answer.Reset()
		}
	case !isRequest && failure != nil:
		a.finished = true
		a.outcome.Failure = text(failure["message"], "agy refused a request")
		// NOTE: the second answer is the one to session/load
		a.outcome.SessionLost = a.answers == 2 && failure["code"] == notFound
	case message["method"] == "session/update" && params != nil:
		if session, ok := str(params["sessionId"]); ok && session != "" {
			a.outcome.Session = session
		}
		return a.update(object(params["update"]))
	}
	return nil
}

func (a *Agy) update(update map[string]any) []Event {
	if update == nil {
		return nil
	}
	switch kind, _ := str(update["sessionUpdate"]); kind {
	case "agent_message_chunk":
		chunk, ok := str(object(update["content"])["text"])
		if !ok {
			return nil
		}
		a.answer.WriteString(chunk)
		if a.replaying {
			return nil
		}
		// NOTE: agy streams its words, so they go on as they come
		return []Event{{"delta", map[string]any{"text": chunk}}}
	case "tool_call":
		// NOTE: the answer is what the agent wrote after its last tool call
		a.answer.Reset()
		if a.replaying {
			return nil
		}
		name := text(update["title"], text(update["kind"], ""))
		a.tools[text(update["toolCallId"], "")] = name
		return tool(name, "started")
	case "tool_call_update":
		status := update["status"]
		if a.replaying || (status != "completed" && status != "failed") {
			return nil
		}
		id := text(update["toolCallId"], "")
		name := a.tools[id]
		delete(a.tools, id)
		if status == "completed" {
			return tool(name, "finished")
		}
		return tool(name, "failed")
	}
	return nil
}

func (a *Agy) Outcome() Outcome {
	outcome := a.outcome
	outcome.Text = a.answer.String()
	if !a.finished {
		outcome.Failure = "agy ended before the turn finished"
	}
	return outcome
}

// largestConfig bounds an MCP config read, which the run may have replaced with anything.
const largestConfig = 1 << 20

// readConfig reads a config file the run can write; as root, never one outside dir or not as's.
func readConfig(dir, name string, as *proc.User) ([]byte, error) {
	var root *os.Root
	if as != nil {
		var err error
		if root, err = os.OpenRoot(dir); err != nil {
			return nil, err
		}
		defer root.Close()
	} else {
		// NOTE: the runner's own user reads nothing the run could not; links may leave home
		name = filepath.Join(dir, name)
	}
	file, info, err := proc.OpenRegular(root, name, as)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info.Size() > largestConfig {
		return nil, fmt.Errorf("larger than %d bytes", largestConfig)
	}
	return io.ReadAll(io.LimitReader(file, largestConfig))
}
