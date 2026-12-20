package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ProcCage/internal/update"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

func waitForUpdateParent() bool {
	if len(os.Args) < 3 || os.Args[1] != "--updated-from" {
		return false
	}
	pid, e := strconv.ParseUint(os.Args[2], 10, 32)
	if e != nil {
		return false
	}
	h, e := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if e == nil {
		defer windows.CloseHandle(h)
		windows.WaitForSingleObject(h, 30000)
	}
	return true
}

func (a *App) updateStatus(msg string) {
	a.mu.Lock()
	a.state.UpdateStatus = msg
	a.mu.Unlock()
	if !a.closing.Load() && a.ctx != nil {
		runtime.EventsEmit(a.ctx, "update-status", msg)
		a.notifyFrontend()
	}
}

func (a *App) checkUpdate(ctx context.Context) {
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(filepath.Base(exe), "ProcCage.exe") || os.Getenv("PROCCAGE_TEST_INSTANCE") != "" {
		return
	}
	root := filepath.Dir(exe)
	if _, err = os.Stat(filepath.Join(root, "VERSION.txt")); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a.updateStatus("正在检查更新")
	p, err := update.Check(ctx, version, func(tag string) { a.updateStatus("正在下载 " + tag) })
	if a.closing.Load() {
		return
	}
	if err != nil {
		a.updateStatus("更新检查或下载失败，下次启动重试")
		return
	}
	if p == nil {
		a.updateStatus("已是最新版本")
		return
	}
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.proxyMu.Lock()
	defer a.proxyMu.Unlock()
	if a.closing.Load() {
		return
	}
	running, _ := a.dedicated.ProcessState()
	if running || a.isProxyRunning() || a.switching.Load() {
		a.mu.Lock()
		a.pendingUpdate = p
		a.mu.Unlock()
		a.updateStatus(p.Tag + " 已就绪，退出时安装")
		return
	}
	a.updateStatus("正在安装 " + p.Tag)
	if !a.closing.CompareAndSwap(false, true) {
		return
	}
	err = p.Install(root, func() error {
		args := []string{"--updated-from", strconv.Itoa(os.Getpid())}
		for _, arg := range os.Args[1:] {
			if arg == "--silent" {
				args = append(args, arg)
			}
		}
		cmd := exec.Command(exe, args...)
		cmd.Dir = root
		return cmd.Start()
	})
	if err != nil {
		a.closing.Store(false)
		a.updateStatus("安装失败，请检查目录权限或文件占用")
		return
	}
	_ = a.finishShutdown()
}

func (a *App) installPending() {
	a.mu.Lock()
	p := a.pendingUpdate
	a.mu.Unlock()
	if p == nil {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if p.Install(filepath.Dir(exe), nil) != nil {
		a.logRuntime("退出时安装更新失败，下次启动重试")
	}
}
