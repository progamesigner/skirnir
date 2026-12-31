package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const minimal = "huginn: http://huginn.test/\nexecutors: {codex: {harness: codex}}\n"

func refused(t *testing.T, text, want string) {
	t.Helper()
	if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("want an error with %q, got %v", want, err)
	}
}

func TestDefaultsFillWhatTheConfigLeavesOut(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	e := c.Executors["codex"]
	if c.BaseURL() != "http://huginn.test" || e.Command != "codex" || e.MCPServer != "huginn" ||
		c.Concurrency != 1 || c.ClaimWait != 30 || c.Token.ValueFrom.Env != "SKIRNIR_TOKEN" {
		t.Fatalf("%+v", c)
	}
}

func TestAKeyTheConfigDoesNotKnowIsRefused(t *testing.T) {
	refused(t, "huginn: http://huginn.test/\nexecutors: {codex: {harness: codex, budget: {daily: 10}}}\n", "budget")
	refused(t, minimal+"credential_env: X\n", "credential_env")
}

func TestAPathWithAVariableThatIsNotSetIsRefused(t *testing.T) {
	for _, line := range []string{"state_dir: $NOT_SET/x", "workspaces: '${NOT_SET}/x'", "token: {value_from: {file: $NOT_SET/x}}"} {
		refused(t, minimal+line+"\n", "$NOT_SET is not set")
	}
	refused(t, "huginn: http://h/\nexecutors: {c: {harness: codex, home: $NOT_SET}}\n", "$NOT_SET is not set")
}

func TestALeaseOutlivesAMissedRenewal(t *testing.T) {
	// NOTE: a lease lasts 90 seconds in Huginn
	for _, every := range []string{"0", "31", "120"} {
		refused(t, minimal+"renew_every: "+every+"\n", "renew_every")
	}
	if _, err := Parse([]byte(minimal + "renew_every: 30\n")); err != nil {
		t.Fatal(err)
	}
}

func TestExecutorsTakeOnlyWhatTheirHarnessHas(t *testing.T) {
	refused(t, "huginn: http://h/\nexecutors: {o: {harness: opencode, home: ~/.config/opencode}}\n", "takes no home")
	refused(t, "huginn: http://h/\nexecutors: {o: {harness: opencode, account_connectors: true}}\n", "has no account connectors")
	refused(t, "huginn: http://h/\nexecutors: {c: {harness: claude, keep_mcp_servers: [x]}}\n", "takes no keep_mcp_servers")
	refused(t, "huginn: http://h/\nexecutors: {c: {harness: codex, mcp_server: a.b}}\n", "mcp_server")
	refused(t, "huginn: http://h/\nexecutors: {c: {harness: gemini}}\n", "harness must be one of")
	refused(t, "huginn: ftp://h/\nexecutors: {c: {harness: codex}}\n", "http or https")
}

func TestAnAgyExecutorTakesAHome(t *testing.T) {
	if _, err := Parse([]byte("huginn: http://h/\nexecutors: {a: {harness: agy, home: ~/.gemini-runs}}\n")); err != nil {
		t.Fatal(err)
	}
}

func TestTheRunnerTokenComesFromTheEnvironment(t *testing.T) {
	c, _ := Parse([]byte(minimal + "token: {value_from: {env: SKIRNIR_TEST_TOKEN}}\n"))
	t.Setenv("SKIRNIR_TEST_TOKEN", "")
	if _, err := c.ReadToken(); err == nil || !strings.Contains(err.Error(), "SKIRNIR_TEST_TOKEN") {
		t.Fatal(err)
	}
	t.Setenv("SKIRNIR_TEST_TOKEN", " runner-key \n")
	if token, _ := c.ReadToken(); token != "runner-key" || os.Getenv("SKIRNIR_TEST_TOKEN") == "" {
		t.Fatal(token)
	}
	// NOTE: serving takes it out of what harnesses inherit
	if token, _ := c.TakeToken(); token != "runner-key" {
		t.Fatal(token)
	}
	if _, ok := os.LookupEnv("SKIRNIR_TEST_TOKEN"); ok {
		t.Fatal("the token stayed in the environment")
	}
}

func TestTheRunnerTokenCanComeFromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	os.WriteFile(path, []byte("from-file\n"), 0o400)
	c, err := Parse([]byte(minimal + "token: {value_from: {file: " + path + "}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if token, _ := c.ReadToken(); token != "from-file" {
		t.Fatal(token)
	}
	refused(t, minimal+"token: {value_from: {env: A, file: B}}\n", "exactly one")
}

func TestTheExampleConfigLoads(t *testing.T) {
	if _, err := Load(filepath.Join("..", "..", "skirnir.example.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestAnExecutorHomeIsInTheHarnessUsersHome(t *testing.T) {
	e := Executor{Home: "~/.codex"}
	if got := e.HomePath(filepath.FromSlash("/home/runs")); got != filepath.FromSlash("/home/runs/.codex") {
		t.Fatal(got)
	}
	if got := (Executor{}).HomePath("/home/runs"); got != "" {
		t.Fatal(got)
	}
}
