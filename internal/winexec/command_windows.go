// Package winexec starts background Windows utilities without showing a console.
package winexec

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func Command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}
