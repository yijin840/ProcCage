package main

import (
	"fmt"

	"ProcCage/internal/engine"
)

// FocusApp brings a hosted application's window forward.
//
// This is the "open" row action. A hosted application that is already protected
// does not need to be restarted - restarting would terminate the user's work and
// change nothing about the protection - so the action is to show it instead. An
// unmanaged instance is not brought forward because ProcCage has no handle for
// it and cannot act on a process it did not start.
func (a *App) FocusApp(name string) (ViewState, error) {
	a.mu.Lock()
	proc := a.managed[name]
	a.mu.Unlock()
	if proc == nil {
		return a.GetState(), fmt.Errorf("%s 不在受管运行中", name)
	}
	if !engine.FocusProcessWindow(uint32(proc.PID())) {
		return a.GetState(), fmt.Errorf("%s 没有可见窗口（可能已最小化到托盘）", name)
	}
	return a.GetState(), nil
}
