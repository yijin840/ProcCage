package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ProcCage/internal/launcher"
	"ProcCage/internal/wfpguard"
	"golang.org/x/sys/windows"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() (result error) {
	exe, err := filepath.Abs(`tools\verify_path\test_protection.exe`)
	if err != nil {
		return err
	}
	g, err := wfpguard.New(exe, 17898)
	if err != nil {
		return err
	}
	if err = g.Install(); err != nil {
		return fmt.Errorf("guard installation: %w", err)
	}
	defer func() {
		if e := g.Remove(); e != nil {
			result = fmt.Errorf("guard cleanup: %w", e)
		}
	}()
	file, err := os.CreateTemp("", "proccage-native-*.txt")
	if err != nil {
		return err
	}
	path := file.Name()
	file.Close()
	os.Remove(path)
	defer os.Remove(path)
	if _, err = launcher.StartNative(exe, []string{"nativecheck", path}, 17898, func() error { return errors.New("deliberate gate failure") }); err == nil {
		return fmt.Errorf("failed protection gate allowed the target to start")
	}
	time.Sleep(250 * time.Millisecond)
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		return fmt.Errorf("target ran after protection gate failed")
	}
	process, err := launcher.StartNative(exe, []string{"nativecheck", path}, 17898, g.CheckRules)
	if err != nil {
		return err
	}
	defer process.Wait()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(process.PID()))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if err = windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	if token.IsElevated() {
		return fmt.Errorf("target token is elevated")
	}
	if err = g.Remove(); err == nil {
		return fmt.Errorf("guard removal succeeded while its target was running")
	}
	var data []byte
	for i := 0; i < 30; i++ {
		data, err = os.ReadFile(path)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("target did not write its environment")
	}
	want := "http://127.0.0.1:17898\nhttp://127.0.0.1:17898\nhttp://127.0.0.1:17898\n"
	if !strings.EqualFold(string(data), want) {
		return fmt.Errorf("target proxy environment was not isolated as expected")
	}
	fmt.Println("Guarded native test process ran with a non-elevated token and dedicated proxy environment.")
	return nil
}
