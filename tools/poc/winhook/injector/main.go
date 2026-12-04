// Injector for the inline-hook PoC.
//
// Starts the target suspended, writes the DLL path into it, runs LoadLibraryA
// on a remote thread, then resumes. This guarantees the hooks are installed
// before the target can open a socket, which matters because the relay can
// only redirect connections that are created after the DLL is loaded.
//
// Usage: injector.exe <dll-path> <program> [args...]
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procOpenProcess    = kernel32.NewProc("OpenProcess")
	procVirtualAllocEx = kernel32.NewProc("VirtualAllocEx")
	procWriteProcMem   = kernel32.NewProc("WriteProcessMemory")
	procCreateRemote   = kernel32.NewProc("CreateRemoteThread")
	procCloseHandle    = kernel32.NewProc("CloseHandle")
	procResumeThread   = kernel32.NewProc("ResumeThread")
)

const (
	processAllAccess = 0x1F0FFF
	memCommit        = 0x1000
	memReserve       = 0x2000
	pageReadWrite    = 0x04
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: injector.exe <dll> <program> [args...]")
		os.Exit(2)
	}
	dll, err := filepath.Abs(os.Args[1])
	if err != nil {
		fatal("resolve dll path: %v", err)
	}
	if _, err := os.Stat(dll); err != nil {
		fatal("dll not found: %v", err)
	}

	target := os.Args[2]
	args := os.Args[3:]

	si := new(syscall.StartupInfo)
	pi := new(syscall.ProcessInformation)
	si.Cb = uint32(unsafe.Sizeof(*si))

	cmdline, err := syscall.UTF16PtrFromString(buildCmdline(target, args))
	if err != nil {
		fatal("build command line: %v", err)
	}

	// CREATE_SUSPENDED so the process cannot run before the DLL is in.
	const createSuspended = 0x00000004
	err = syscall.CreateProcess(
		nil, cmdline, nil, nil, false,
		createSuspended, nil, nil, si, pi,
	)
	if err != nil {
		fatal("CreateProcess: %v", err)
	}
	fmt.Printf("[injector] target pid=%d created suspended\n", pi.ProcessId)

	if err := inject(pi.Process, dll); err != nil {
		syscall.TerminateProcess(pi.Process, 1)
		fatal("inject: %v", err)
	}
	fmt.Printf("[injector] dll loaded, resuming\n")

	r, _, _ := procResumeThread.Call(uintptr(pi.Thread))
	if r == 0xFFFFFFFF {
		fatal("ResumeThread failed")
	}

	// Wait so the PoC output stays in order.
	var exitCode uint32
	syscall.WaitForSingleObject(pi.Process, syscall.INFINITE)
	syscall.GetExitCodeProcess(pi.Process, &exitCode)
	fmt.Printf("[injector] target exited with code %d\n", exitCode)

	procCloseHandle.Call(uintptr(pi.Thread))
	procCloseHandle.Call(uintptr(pi.Process))
}

func inject(hProcess syscall.Handle, dll string) error {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	loadLibrary := k32.NewProc("LoadLibraryA")
	addr := loadLibrary.Addr()
	if addr == 0 {
		return fmt.Errorf("LoadLibraryA not found")
	}

	pathBytes := append([]byte(dll), 0)
	remote, _, err := procVirtualAllocEx.Call(
		uintptr(hProcess), 0, uintptr(len(pathBytes)),
		memCommit|memReserve, pageReadWrite,
	)
	if remote == 0 {
		return fmt.Errorf("VirtualAllocEx: %v", err)
	}

	var written uintptr
	r, _, err := procWriteProcMem.Call(
		uintptr(hProcess), remote,
		uintptr(unsafe.Pointer(&pathBytes[0])), uintptr(len(pathBytes)),
		uintptr(unsafe.Pointer(&written)),
	)
	if r == 0 {
		return fmt.Errorf("WriteProcessMemory: %v", err)
	}

	thread, _, err := procCreateRemote.Call(
		uintptr(hProcess), 0, 0, addr, remote, 0, 0,
	)
	if thread == 0 {
		return fmt.Errorf("CreateRemoteThread: %v", err)
	}
	syscall.WaitForSingleObject(syscall.Handle(thread), 10000)
	procCloseHandle.Call(thread)
	return nil
}

func buildCmdline(target string, args []string) string {
	out := quote(target)
	for _, a := range args {
		out += " " + quote(a)
	}
	return out
}

func quote(s string) string {
	if s == "" {
		return `""`
	}
	needQuote := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '"' {
			needQuote = true
			break
		}
	}
	if !needQuote {
		return s
	}
	return `"` + s + `"`
}

func fatal(format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "[injector] "+format+"\n", a...)
	os.Exit(1)
}
