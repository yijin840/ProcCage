package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Never stop a persistent service or a driver installed by a different
// application. Derive the expected path from the helper, not its arguments.
func stopIfIdle(cfg *windows.QUERY_SERVICE_CONFIG, expected string, idle, stop func() error) error {
	path := strings.TrimPrefix(strings.Trim(windows.UTF16PtrToString(cfg.BinaryPathName), `"`), `\??\`)
	if cfg.ServiceType != windows.SERVICE_KERNEL_DRIVER || cfg.StartType != windows.SERVICE_DISABLED ||
		!strings.EqualFold(path, expected) {
		return fmt.Errorf("not our transient driver: %s", path)
	}
	if err := idle(); err != nil {
		return fmt.Errorf("cannot confirm idle: %w", err)
	}
	return stop()
}

func releaseDriver(idle func() error) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(scm)
	name, _ := windows.UTF16PtrFromString("WinDivert")
	h, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_CONFIG|windows.SERVICE_QUERY_STATUS|windows.SERVICE_STOP)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(h)
	service := mgr.Service{Handle: h, Name: "WinDivert"}
	status, err := service.Query()
	if err != nil || status.State == svc.Stopped {
		return err
	}
	if status.State != svc.Running {
		return fmt.Errorf("unexpected service state %d", status.State)
	}
	// QueryServiceConfigW has an 8 KiB maximum. Keep this handle throughout
	// the check and stop so a replacement service cannot be targeted by name.
	var buf [1024]uint64
	cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
	var needed uint32
	if err := windows.QueryServiceConfig(h, cfg, uint32(unsafe.Sizeof(buf)), &needed); err != nil {
		return err
	}
	return stopIfIdle(cfg, filepath.Join(filepath.Dir(exe), "WinDivert64.sys"), idle, func() error {
		// WinDivert already marks its transient service for deletion. Do not
		// delete it or force a retry if another client races the idle snapshot.
		_, err := service.Control(svc.Stop)
		if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return nil
		}
		if err != nil {
			return err
		}
		deadline := time.Now().Add(time.Second)
		for {
			status, err := service.Query()
			if err != nil || status.State == svc.Stopped {
				return err
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("driver still in state %d", status.State)
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
}
