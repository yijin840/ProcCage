package main

import (
	"fmt"
	"net"
	"os"
	"testing"

	"ProcCage/internal/config"
	"golang.org/x/sys/windows"
)

func TestLiveNormalQuitStopsOnlyOwnedCore(t *testing.T) {
	if os.Getenv("PROCCAGE_LIVE_QUIT") != "1" {
		t.Skip("explicit opt-in required")
	}
	a := &App{cfg: &config.AppConfig{ClashPort: 7897}, store: config.NewStore(t.TempDir()), stopCh: make(chan struct{})}
	st, err := a.StartDedicatedNode("🇺🇸【北美洲】美国02原生丨直连【2x】")
	if err != nil {
		t.Fatal(err)
	}
	if !st.ProcessRunning || !st.ListenerOwned {
		t.Fatal("dedicated listener not owned")
	}
	_, pid := a.dedicated.ProcessState()
	if err := a.Quit(); err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err == nil {
		windows.CloseHandle(h)
		t.Fatal("owned core survived normal quit")
	}
}

func TestLiveDisconnectReconnectKeepsPort(t *testing.T) {
	if os.Getenv("PROCCAGE_LIVE_QUIT") != "1" {
		t.Skip("explicit opt-in required")
	}
	node := "🇺🇸【北美洲】美国02原生丨直连【2x】"
	dir := t.TempDir()
	a := &App{cfg: &config.AppConfig{ClashPort: 7897, DedicatedNode: node}, cfgDir: dir, store: config.NewStore(dir), stopCh: make(chan struct{})}
	first, err := a.StartDedicatedNode(node)
	if err != nil {
		t.Fatal(err)
	}
	defer a.shutdown()
	if _, err = a.DisconnectChannel(); err != nil {
		t.Fatal(err)
	}
	running, _ := a.dedicated.ProcessState()
	if running {
		t.Fatal("core still running")
	}
	second, err := a.StartDedicatedNode(node)
	if err != nil {
		t.Fatal(err)
	}
	if first.Port != second.Port || second.PortChanged {
		t.Fatalf("port changed: %d -> %d", first.Port, second.Port)
	}
	if _, err = a.DisconnectChannel(); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", first.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	third, err := a.StartDedicatedNode(node)
	if err != nil {
		t.Fatal(err)
	}
	if third.Port == first.Port || !third.PortChanged {
		t.Fatal("occupied port was not reported")
	}
}
