// Package config reads Skírnir's YAML config: where Huginn is and what each executor runs.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Harness facts Skírnir needs before it runs anything.
type Kind struct {
	// The variable that points the harness at the account in `home`; empty has none.
	HomeEnv string
	// The flag that points the harness at the account in `home` when no variable does.
	HomeFlag string
	// Whether the account's own MCP servers are turned off one by one.
	Filtering bool
	// Whether the account brings tools of its own from the vendor, e.g. claude.ai's.
	Connected bool
}

var Kinds = map[string]Kind{
	"codex":    {HomeEnv: "CODEX_HOME", Filtering: true, Connected: true},
	"claude":   {HomeEnv: "CLAUDE_CONFIG_DIR", Connected: true},
	"copilot":  {HomeEnv: "COPILOT_HOME", Filtering: true},
	"opencode": {Filtering: true},
	"agy":      {HomeFlag: "--gemini-dir", Filtering: true},
}

var mcpName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// What an executor name stands for on this machine: a harness and its account.
type Executor struct {
	Harness string   `yaml:"harness"`
	Command string   `yaml:"command"`
	Home    string   `yaml:"home"`
	Args    []string `yaml:"args"`
	// The name the harness gives Huginn's worker MCP server for this job.
	MCPServer string `yaml:"mcp_server"`
	// The account's own MCP servers a job may still use.
	KeepMCPServers []string `yaml:"keep_mcp_servers"`
	// They reach the owner's mail and files past Huginn's bindings and approvals.
	AccountConnectors bool `yaml:"account_connectors"`
}

func (e Executor) Kind() Kind { return Kinds[e.Harness] }

// HomePath is the account's directory, with ~ as home when given; empty when it names none.
func (e Executor) HomePath(home string) string {
	if e.Home == "" {
		return ""
	}
	return expandIn(e.Home, home)
}

// Kept says whether a job may see the account's MCP server with this name.
func (e Executor) Kept(name string) bool {
	return name == e.MCPServer || slices.Contains(e.KeepMCPServers, name)
}

// Secret is a value read from the environment or a file, as Huginn's config reads one.
type Secret struct {
	ValueFrom struct {
		Env  string `yaml:"env"`
		File string `yaml:"file"`
	} `yaml:"value_from"`
}

type Config struct {
	Huginn string `yaml:"huginn"`
	// The runner token, Huginn's runners.<name>.token.
	Token    Secret `yaml:"token"`
	StateDir string `yaml:"state_dir"`
	// Where each workspace key gets its directory; empty puts them in state_dir.
	Workspaces string `yaml:"workspaces"`
	// A workspace no run has held this long is deleted.
	WorkspaceIdleDays float64 `yaml:"workspace_idle_days"`
	Concurrency       int     `yaml:"concurrency"`
	ClaimWait         int     `yaml:"claim_wait"`
	RenewEvery        float64 `yaml:"renew_every"`
	// How often an attempt's progress goes to Huginn.
	EventsEvery float64 `yaml:"events_every"`
	// Variables beyond the basics that harnesses get from the runner's environment.
	PassEnv []string `yaml:"pass_env"`
	// The user harnesses run as when the runner runs as root (Linux only).
	RunAs     string              `yaml:"run_as"`
	Executors map[string]Executor `yaml:"executors"`
}

// Load reads and checks the config at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads a config; a key it does not know is an error, never ignored.
func Parse(data []byte) (*Config, error) {
	c := Config{
		StateDir:          "~/.local/state/skirnir",
		WorkspaceIdleDays: 14,
		Concurrency:       1,
		ClaimWait:         30,
		RenewEvery:        30,
		EventsEvery:       1,
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: %w", err)
	}
	if c.Token.ValueFrom == (Secret{}).ValueFrom {
		c.Token.ValueFrom.Env = "SKIRNIR_TOKEN"
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &c, nil
}

func (c *Config) check() error {
	u, err := url.Parse(c.Huginn)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("huginn must be an http or https URL, not %q", c.Huginn)
	}
	from := c.Token.ValueFrom
	if (from.Env == "") == (from.File == "") {
		return errors.New("token: value_from must be exactly one of {env: NAME} or {file: PATH}")
	}
	switch {
	case c.WorkspaceIdleDays <= 0:
		return errors.New("workspace_idle_days must be above 0")
	case c.Concurrency < 1 || c.Concurrency > 16:
		return errors.New("concurrency must be 1 to 16")
	case c.ClaimWait < 1 || c.ClaimWait > 30:
		return errors.New("claim_wait must be 1 to 30")
	case c.RenewEvery <= 0 || c.RenewEvery > 30:
		// NOTE: Huginn's lease lasts 90 seconds, and must outlive a missed renewal
		return errors.New("renew_every must be above 0 and at most 30")
	case c.EventsEvery <= 0:
		return errors.New("events_every must be above 0")
	case c.RunAs != "" && runtime.GOOS != "linux":
		return errors.New("run_as works on Linux only; elsewhere run Skírnir as its own user")
	case len(c.Executors) == 0:
		return errors.New("executors: name at least one")
	}
	for _, path := range []string{c.StateDir, c.Workspaces, from.File} {
		if err := checkVariables(path); err != nil {
			return err
		}
	}
	for name, e := range c.Executors {
		if err := c.checkExecutor(name, &e); err != nil {
			return fmt.Errorf("executors.%s: %w", name, err)
		}
		c.Executors[name] = e
	}
	return nil
}

func (c *Config) checkExecutor(name string, e *Executor) error {
	kind, ok := Kinds[e.Harness]
	if !ok {
		return fmt.Errorf("harness must be one of codex, claude, copilot, opencode, agy, not %q", e.Harness)
	}
	if e.Command == "" {
		e.Command = e.Harness
	}
	if e.MCPServer == "" {
		e.MCPServer = "huginn"
	}
	switch {
	case name == "":
		return errors.New("an executor needs a name")
	case !mcpName.MatchString(e.MCPServer):
		return fmt.Errorf("mcp_server %q may hold only letters, digits, _ and -", e.MCPServer)
	case e.Home != "" && kind.HomeEnv == "" && kind.HomeFlag == "":
		return fmt.Errorf("a %s executor takes no home", e.Harness)
	case len(e.KeepMCPServers) > 0 && !kind.Filtering:
		return fmt.Errorf("a %s executor takes no keep_mcp_servers", e.Harness)
	case e.AccountConnectors && !kind.Connected:
		return fmt.Errorf("a %s executor has no account connectors", e.Harness)
	}
	return checkVariables(e.Home)
}

// checkVariables refuses a path with a variable that is not set, which would lead elsewhere.
func checkVariables(path string) (err error) {
	os.Expand(path, func(name string) string {
		if _, ok := os.LookupEnv(name); !ok {
			err = fmt.Errorf("%s: $%s is not set", path, name)
		}
		return ""
	})
	return err
}

// BaseURL is Huginn's address without a trailing slash.
func (c *Config) BaseURL() string { return strings.TrimRight(c.Huginn, "/") }

func (c *Config) StatePath() string { return Expand(c.StateDir) }

func (c *Config) WorkspacesPath() string {
	if c.Workspaces == "" {
		return filepath.Join(c.StatePath(), "workspaces")
	}
	return Expand(c.Workspaces)
}

func (c *Config) WorkspaceIdle() time.Duration {
	return time.Duration(c.WorkspaceIdleDays * float64(24*time.Hour))
}

func (c *Config) RenewInterval() time.Duration { return seconds(c.RenewEvery) }

func (c *Config) EventsInterval() time.Duration { return seconds(c.EventsEvery) }

// ReadToken reads the runner token from where the config says it is.
func (c *Config) ReadToken() (string, error) {
	from := c.Token.ValueFrom
	if from.File != "" {
		data, err := os.ReadFile(Expand(from.File))
		if err != nil {
			return "", fmt.Errorf("token: %w", err)
		}
		if token := strings.TrimSpace(string(data)); token != "" {
			return token, nil
		}
		return "", fmt.Errorf("%s holds no runner token", from.File)
	}
	if token := strings.TrimSpace(os.Getenv(from.Env)); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("%s holds no runner token", from.Env)
}

// TakeToken reads the runner token and leaves it out of the environment harnesses see.
func (c *Config) TakeToken() (string, error) {
	token, err := c.ReadToken()
	if err == nil && c.Token.ValueFrom.Env != "" {
		// NOTE: harnesses get only what the allowlist lets through; one more guard
		_ = os.Unsetenv(c.Token.ValueFrom.Env)
	}
	return token, err
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// Expand resolves ~ and $VARIABLES in a path.
func Expand(path string) string { return expandIn(path, "") }

// expandIn is Expand with ~ as home, or the runner's own home when home is empty.
func expandIn(path, home string) string {
	path = os.ExpandEnv(path)
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			path = filepath.Join(home, path[1:])
		}
	}
	return filepath.Clean(path)
}
