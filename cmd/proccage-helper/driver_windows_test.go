package main

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestStopIfIdle(t *testing.T) {
	const path = `C:\ProcCage\bin\WinDivert64.sys`
	const own = `\??\` + path
	for _, tc := range []struct {
		name, path          string
		start, kind         uint32
		probeErr, errorStop error
		probe, stop         bool
	}{
		{"idle", own, windows.SERVICE_DISABLED, windows.SERVICE_KERNEL_DRIVER, nil, nil, true, true},
		{"shared", own, windows.SERVICE_DISABLED, windows.SERVICE_KERNEL_DRIVER, windows.ERROR_BUSY, nil, true, false},
		{"unknown", own, windows.SERVICE_DISABLED, windows.SERVICE_KERNEL_DRIVER, windows.ERROR_ACCESS_DENIED, nil, true, false},
		{"foreign", `C:\Other\WinDivert64.sys`, windows.SERVICE_DISABLED, windows.SERVICE_KERNEL_DRIVER, nil, nil, false, false},
		{"persistent", own, windows.SERVICE_AUTO_START, windows.SERVICE_KERNEL_DRIVER, nil, nil, false, false},
		{"nonDriver", own, windows.SERVICE_DISABLED, windows.SERVICE_WIN32_OWN_PROCESS, nil, nil, false, false},
		{"stopFailed", own, windows.SERVICE_DISABLED, windows.SERVICE_KERNEL_DRIVER, nil, windows.ERROR_BUSY, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := windows.UTF16PtrFromString(tc.path)
			cfg := windows.QUERY_SERVICE_CONFIG{BinaryPathName: p, StartType: tc.start, ServiceType: tc.kind}
			probed, stopped := false, false
			err := stopIfIdle(&cfg, path, func() error { probed = true; return tc.probeErr }, func() error {
				if !probed || stopped {
					t.Fatal("unsafe stop order")
				}
				stopped = true
				return tc.errorStop
			})
			if probed != tc.probe || stopped != tc.stop || (!stopped && err == nil) || (stopped && !errors.Is(err, tc.errorStop)) {
				t.Fatalf("probe=%t stop=%t err=%v", probed, stopped, err)
			}
		})
	}
}
