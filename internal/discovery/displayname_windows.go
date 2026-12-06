//go:build windows

package discovery

import (
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	versionDLL              = windows.NewLazySystemDLL("version.dll")
	procGetFileVerInfoSizeW = versionDLL.NewProc("GetFileVersionInfoSizeW")
	procGetFileVerInfoW     = versionDLL.NewProc("GetFileVersionInfoW")
	procVerQueryValueW      = versionDLL.NewProc("VerQueryValueW")
)

// DisplayName returns a stable, user-facing application name for an executable.
// Known apps use their canonical name; other executables prefer PE FileDescription
// or ProductName (e.g. "Microsoft Edge" for msedge.exe) before falling back to
// the filename stem.
func DisplayName(exePath string) string {
	exePath = strings.TrimSpace(exePath)
	if exePath == "" {
		return ""
	}
	if found, ok := Classify(exePath); ok && found.Name != "" {
		return found.Name
	}
	if desc := peVersionDisplayName(exePath); desc != "" {
		return desc
	}
	base := filepath.Base(exePath)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func peVersionDisplayName(exePath string) string {
	pathPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return ""
	}
	var handle uint32
	size, _, _ := procGetFileVerInfoSizeW.Call(uintptr(unsafe.Pointer(pathPtr)), uintptr(unsafe.Pointer(&handle)))
	if size == 0 || size > 4*1024*1024 {
		return ""
	}
	buf := make([]byte, size)
	ok, _, _ := procGetFileVerInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		size,
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if ok == 0 {
		return ""
	}

	var langs []string
	if trans := queryVerTranslation(buf); trans != "" {
		langs = append(langs, trans)
	}
	langs = append(langs, "040904b0", "080404b0", "040904e4", "000004b0")

	for _, field := range []string{"FileDescription", "ProductName"} {
		for _, lang := range langs {
			val := queryVerString(buf, fmt.Sprintf(`\StringFileInfo\%s\%s`, lang, field))
			val = strings.TrimSpace(val)
			if isUsefulDisplayName(val) {
				return val
			}
		}
	}
	return ""
}

func queryVerTranslation(buf []byte) string {
	sub, err := windows.UTF16PtrFromString(`\VarFileInfo\Translation`)
	if err != nil {
		return ""
	}
	var ptr uintptr
	var length uint32
	ok, _, _ := procVerQueryValueW.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(sub)),
		uintptr(unsafe.Pointer(&ptr)),
		uintptr(unsafe.Pointer(&length)),
	)
	if ok == 0 || ptr == 0 || length < 4 {
		return ""
	}
	pair := (*[2]uint16)(unsafe.Pointer(ptr))
	return fmt.Sprintf("%04x%04x", pair[0], pair[1])
}

func queryVerString(buf []byte, query string) string {
	sub, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return ""
	}
	var ptr uintptr
	var length uint32
	ok, _, _ := procVerQueryValueW.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(sub)),
		uintptr(unsafe.Pointer(&ptr)),
		uintptr(unsafe.Pointer(&length)),
	)
	if ok == 0 || ptr == 0 || length == 0 {
		return ""
	}
	u16 := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), length)
	return windows.UTF16ToString(u16)
}

func isUsefulDisplayName(s string) bool {
	if s == "" || len(s) > 80 {
		return false
	}
	lower := strings.ToLower(s)
	if strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".dll") {
		return false
	}
	return true
}
