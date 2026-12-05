// Control for stage 1: starts the target exactly like the launcher would, but
// without injecting the hook. Any difference between this and stage1verify is
// caused by the injection, not by how the process was spawned.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	exe := os.Args[1]
	os.Unsetenv("ELECTRON_RUN_AS_NODE")
	os.Unsetenv("NODE_OPTIONS")
	c := exec.Command(exe)
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		fmt.Println("[plain] start err:", err)
		return
	}
	fmt.Println("[plain] started pid", c.Process.Pid)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", c.Process.Pid), "/NH").Output()
		if !strings.Contains(string(out), fmt.Sprint(c.Process.Pid)) {
			fmt.Println("[plain] exited on its own")
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	fmt.Println("[plain] still running after 15s")
	c.Process.Kill()
}
