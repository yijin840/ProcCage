package mihomo

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"ProcCage/internal/winexec"
	"golang.org/x/sys/windows"
)

func TestDedicatedJobTerminatesItsChildOnClose(t *testing.T) {
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	cmd := winexec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Start-Sleep -Seconds 30")
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		t.Fatal(err)
	}
	err = windows.AssignProcessToJobObject(job, proc)
	windows.CloseHandle(proc)
	if err != nil {
		windows.CloseHandle(job)
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	windows.CloseHandle(job)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("job close did not terminate its child")
	}
}

func TestPrivateRuntimeDirectoryCanStoreAndRemoveConfig(t *testing.T) {
	dir, err := privateRuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}
