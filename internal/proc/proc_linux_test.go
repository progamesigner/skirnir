package proc

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAHarnessEndsWithARunnerThatIsKilled(t *testing.T) {
	if os.Getenv("PROC_TEST_RUNNER") != "" {
		cmd := exec.Command("sleep", "30")
		Prepare(cmd, nil)
		if _, err := Start(cmd); err != nil {
			panic(err)
		}
		fmt.Println(cmd.Process.Pid)
		time.Sleep(30 * time.Second)
		return
	}
	runner := exec.Command(os.Args[0], "-test.run=^TestAHarnessEndsWithARunnerThatIsKilled$")
	runner.Env = append(os.Environ(), "PROC_TEST_RUNNER=1")
	output, err := runner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(output).ReadString('\n')
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal("the runner started no harness:", line)
	}
	_ = runner.Process.Kill()
	_ = runner.Wait()
	for range 100 {
		// NOTE: one nobody has reaped yet shows no command line
		if line, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err != nil || len(line) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if harness, err := os.FindProcess(pid); err == nil {
		_ = harness.Kill()
	}
	t.Fatal("the harness outlived its killed runner")
}
