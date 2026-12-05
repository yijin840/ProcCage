package main

import (
	"ProcCage/internal/config"
	"os"
	"testing"
)

func TestDedicatedNodeRefusesWhileConfiguredProcessRuns(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: &config.AppConfig{Apps: []config.App{{Name: "current", ExePath: path, Enabled: true}}}}
	if _, err = a.StartDedicatedNode("candidate"); err == nil {
		t.Fatal("started a switching operation with a running target")
	}
	if running, _ := a.dedicated.ProcessState(); running {
		t.Fatal("started the dedicated process")
	}
}

func TestDedicatedNodeRefusesDamagedConfiguration(t *testing.T) {
	a := &App{cfg: &config.AppConfig{}, configBroken: true}
	if _, err := a.StartDedicatedNode("candidate"); err == nil {
		t.Fatal("accepted damaged configuration")
	}
}

// Explicitly opt in: this test starts an independent core and uses a real
// authorized outbound. It never writes the user's Verge configuration.
func TestDedicatedNodeRealCoreOptIn(t *testing.T) {
	name := os.Getenv("PROCCAGE_TEST_NODE")
	if name == "" {
		t.Skip("no authorized node supplied")
	}
	a := &App{cfg: &config.AppConfig{}, store: config.NewStore(t.TempDir())}
	status, err := a.StartDedicatedNode(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.StopDedicatedNode(); err != nil {
			t.Error(err)
		}
	})
	if !status.ProcessRunning || !status.ListenerOwned || status.ExitIP == "" {
		t.Fatal("dedicated core did not establish the expected evidence")
	}
	current, err := a.GetDedicatedStatus()
	if err != nil || !current.ProcessRunning || !current.ListenerOwned || current.Node != name {
		t.Fatal("dedicated status did not reflect the owned listener")
	}
	if err = a.StopDedicatedNode(); err != nil {
		t.Fatal(err)
	}
	current, err = a.GetDedicatedStatus()
	if err != nil || current.ProcessRunning || current.ListenerOwned {
		t.Fatal("dedicated status remained active after stop")
	}
}
