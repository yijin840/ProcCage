package main

import (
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
