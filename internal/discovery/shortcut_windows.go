//go:build windows

package discovery

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32              = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx = ole32.NewProc("CoInitializeEx")
	procCoUninitialize = ole32.NewProc("CoUninitialize")
	procCoCreateInst   = ole32.NewProc("CoCreateInstance")

	clsidShellLink = windows.GUID{Data1: 0x00021401, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW = windows.GUID{Data1: 0x000214F9, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersist    = windows.GUID{Data1: 0x0000010B, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

type comVtbl struct {
	methods [32]uintptr
}

type comObj struct {
	vtbl *comVtbl
}

func (o *comObj) release() {
	if o != nil {
		syscall.SyscallN(o.vtbl.methods[2], uintptr(unsafe.Pointer(o)))
	}
}

// ResolveShortcutTarget reads the target file path from a Windows .lnk file via
// IShellLinkW without executing any shortcut command or arguments.
func ResolveShortcutTarget(lnkPath string) (string, error) {
	if !strings.EqualFold(filepath.Ext(lnkPath), ".lnk") {
		return "", errors.New("不是有效的 .lnk 快捷方式")
	}
	absLnk, err := filepath.Abs(lnkPath)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(absLnk); err != nil {
		return "", fmt.Errorf("快捷方式不存在: %w", err)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, 0x2) // COINIT_APARTMENTTHREADED
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var shellLink *comObj
	hr, _, _ = procCoCreateInst.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&shellLink)),
	)
	if int32(hr) < 0 || shellLink == nil {
		return "", fmt.Errorf("初始化快捷方式解析器失败 (0x%x)", uint32(hr))
	}
	defer shellLink.release()

	var persistFile *comObj
	hr, _, _ = syscall.SyscallN(
		shellLink.vtbl.methods[0], // QueryInterface
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&iidIPersist)),
		uintptr(unsafe.Pointer(&persistFile)),
	)
	if int32(hr) < 0 || persistFile == nil {
		return "", fmt.Errorf("查询快捷方式读取接口失败 (0x%x)", uint32(hr))
	}
	defer persistFile.release()

	lnkUTF16, err := windows.UTF16PtrFromString(absLnk)
	if err != nil {
		return "", err
	}
	hr, _, _ = syscall.SyscallN(
		persistFile.vtbl.methods[5], // IPersistFile::Load(pszFileName, dwMode)
		uintptr(unsafe.Pointer(persistFile)),
		uintptr(unsafe.Pointer(lnkUTF16)),
		0, // STGM_READ
	)
	if int32(hr) < 0 {
		return "", fmt.Errorf("无法读取快捷方式内容 (0x%x)", uint32(hr))
	}

	buf := make([]uint16, 4096)
	hr, _, _ = syscall.SyscallN(
		shellLink.vtbl.methods[3], // IShellLinkW::GetPath(pszFile, cch, pfd, fFlags)
		uintptr(unsafe.Pointer(shellLink)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
		0x4, // SLGP_RAWPATH
	)
	target := strings.TrimSpace(windows.UTF16ToString(buf))
	if int32(hr) < 0 || target == "" {
		// Retry with standard flags in case SLGP_RAWPATH returned empty for a shell link.
		buf = make([]uint16, 4096)
		hr, _, _ = syscall.SyscallN(
			shellLink.vtbl.methods[3],
			uintptr(unsafe.Pointer(shellLink)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			0,
			0,
		)
		if int32(hr) < 0 {
			return "", fmt.Errorf("无法提取快捷方式目标路径 (0x%x)", uint32(hr))
		}
		target = strings.TrimSpace(windows.UTF16ToString(buf))
	}
	if target == "" {
		return "", errors.New("该快捷方式没有指向可执行文件（可能是应用商店快捷方式，请从列表选择或拖入 .exe）")
	}
	target = os.ExpandEnv(target)
	if !strings.EqualFold(filepath.Ext(target), ".exe") {
		return "", fmt.Errorf("快捷方式目标不是 .exe 程序：%s", filepath.Base(target))
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("快捷方式指向的程序不存在：%s", target)
	}
	return filepath.Clean(target), nil
}
