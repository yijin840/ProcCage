package launcher

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Least-privilege launch.
//
// ProcCage runs elevated because injecting a DLL and writing firewall rules need
// administrator rights. The application it launches must NOT inherit that: a
// browser or editor running as administrator is a security downgrade for the
// user's whole session, and it also breaks applications that refuse to run
// elevated.
//
// The supported approach is to take the token of the interactive shell
// (explorer.exe runs as the logged-on user at medium integrity), duplicate it,
// and create the target with CreateProcessWithTokenW + CREATE_SUSPENDED. ProcCage
// then injects into the suspended process and resumes it, so the hook is in place
// before the target executes a single instruction.
//
// If this path fails, Start refuses. It never falls back to a plain
// CreateProcess, because that fallback would silently launch the application with
// administrator rights - the exact outcome this function exists to prevent.

var (
	advapi32 = windows.NewLazySystemDLL("advapi32.dll")
	userenv  = windows.NewLazySystemDLL("userenv.dll")

	procCreateProcessWithTokenW = advapi32.NewProc("CreateProcessWithTokenW")
	procDuplicateTokenEx        = advapi32.NewProc("DuplicateTokenEx")
	procCreateEnvironmentBlock  = userenv.NewProc("CreateEnvironmentBlock")
	procDestroyEnvironmentBlock = userenv.NewProc("DestroyEnvironmentBlock")
	procWTSGetActiveConsole     = kernel32.NewProc("WTSGetActiveConsoleSessionId")
)

const (
	logonWithProfile = 0x00000001
	// createUnicodeEnvironment is required when a custom environment block is
	// supplied, so the block is read as UTF-16 rather than as ANSI.
	createUnicodeEnvironment = 0x00000400
	securityImpersonation    = 2
	tokenPrimary             = 1
	tokenAssignPrimary       = 0x0001
	tokenDuplicate           = 0x0002
	tokenQuery               = 0x0008
)

// interactiveUserToken duplicates the token of the shell that owns the active
// console session.
//
// Matching on session id matters: on a machine with multiple logged-on users,
// taking the first explorer.exe would launch the application as somebody else.
func interactiveUserToken() (windows.Token, error) {
	session, _, _ := procWTSGetActiveConsole.Call()
	if session == 0xFFFFFFFF {
		return 0, errors.New("无法确定活动会话")
	}

	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, fmt.Errorf("无法枚举进程: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var explorerPID uint32
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if !equalFoldUTF16(entry.ExeFile[:], "explorer.exe") {
			continue
		}
		var pidSession uint32
		if ok, _ := processSession(entry.ProcessID, &pidSession); ok && pidSession == uint32(session) {
			explorerPID = entry.ProcessID
			break
		}
	}
	if explorerPID == 0 {
		return 0, errors.New("未找到当前会话的 Explorer 进程，无法获取普通用户令牌")
	}

	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, explorerPID)
	if err != nil {
		return 0, fmt.Errorf("无法打开 Explorer 进程: %w", err)
	}
	defer windows.CloseHandle(h)

	var tok windows.Token
	if err := windows.OpenProcessToken(h, tokenDuplicate|tokenAssignPrimary|tokenQuery, &tok); err != nil {
		return 0, fmt.Errorf("无法读取 Explorer 令牌: %w", err)
	}
	defer tok.Close()

	var dup windows.Token
	r, _, e := procDuplicateTokenEx.Call(
		uintptr(tok), windows.MAXIMUM_ALLOWED, 0, securityImpersonation, tokenPrimary,
		uintptr(unsafe.Pointer(&dup)))
	if r == 0 {
		return 0, fmt.Errorf("复制用户令牌失败: %v", e)
	}
	return dup, nil
}

// startAsInteractiveUser creates the process suspended under the shell's token.
func startAsInteractiveUser(exePath, cmdline string) (*processHandles, error) {
	return startAsInteractiveUserWithEnv(exePath, cmdline, nil)
}

func startAsInteractiveUserWithEnv(exePath, cmdline string, overrides map[string]string) (*processHandles, error) {
	token, err := interactiveUserToken()
	if err != nil {
		return nil, err
	}
	defer token.Close()

	// The environment must come from the user's token, not from ProcCage's: the
	// elevated process has a different PATH, TEMP and profile pointers, and an
	// application launched with the wrong TEMP behaves in ways the user cannot
	// explain.
	var envPtr *uint16
	if r, _, e := procCreateEnvironmentBlock.Call(
		uintptr(unsafe.Pointer(&envPtr)), uintptr(token), 0); r == 0 || envPtr == nil {
		return nil, fmt.Errorf("无法创建普通用户环境: %v", e)
	}
	defer procDestroyEnvironmentBlock.Call(uintptr(unsafe.Pointer(envPtr)))
	var customEnv []uint16
	if len(overrides) != 0 {
		customEnv, err = buildUserEnvironment(envPtr, overrides)
		if err != nil {
			return nil, err
		}
		envPtr = &customEnv[0]
	}

	appPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return nil, err
	}
	cmdPtr, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		return nil, err
	}

	si := new(windows.StartupInfo)
	si.Cb = uint32(unsafe.Sizeof(*si))
	// The desktop must be named explicitly: CreateProcessWithTokenW does not
	// inherit the interactive desktop the way a normal child would.
	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si.Desktop = desktop
	pi := new(windows.ProcessInformation)

	flags := uintptr(createSuspended | createUnicodeEnvironment)
	r, _, e := procCreateProcessWithTokenW.Call(
		uintptr(token),
		logonWithProfile,
		uintptr(unsafe.Pointer(appPtr)),
		uintptr(unsafe.Pointer(cmdPtr)),
		flags,
		uintptr(unsafe.Pointer(envPtr)),
		0, // current directory inherited from the user profile
		uintptr(unsafe.Pointer(si)),
		uintptr(unsafe.Pointer(pi)),
	)
	runtime.KeepAlive(customEnv)
	if r == 0 {
		return nil, fmt.Errorf("以普通用户身份启动失败: %v", e)
	}

	return &processHandles{process: pi.Process, thread: pi.Thread, pid: pi.ProcessId}, nil
}

// buildUserEnvironment copies the token's UTF-16 environment and replaces
// names case-insensitively. It never mutates the user's system environment.
func buildUserEnvironment(block *uint16, overrides map[string]string) ([]uint16, error) {
	if block == nil {
		return nil, errors.New("普通用户环境不可用")
	}
	values := map[string]string{}
	for name, value := range overrides {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return nil, errors.New("环境变量无效")
		}
		values[strings.ToUpper(name)] = name + "=" + value
	}
	var entries []string
	const maxUnits = 1 << 20
	at := func(i int) uint16 { return *(*uint16)(unsafe.Add(unsafe.Pointer(block), uintptr(i)*2)) }
	for start := 0; start < maxUnits; {
		end := start
		for end < maxUnits && at(end) != 0 {
			end++
		}
		if end == maxUnits {
			return nil, errors.New("普通用户环境过长")
		}
		if end == start {
			break
		}
		units := make([]uint16, end-start)
		for i := range units {
			units[i] = at(start + i)
		}
		entry := string(utf16.Decode(units))
		index := strings.IndexByte(entry, '=')
		if index <= 0 {
			entries = append(entries, entry)
		} else if _, replace := values[strings.ToUpper(entry[:index])]; !replace {
			entries = append(entries, entry)
		}
		start = end + 1
	}
	for _, entry := range values {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return strings.ToUpper(entries[i]) < strings.ToUpper(entries[j]) })
	out := make([]uint16, 0)
	for _, entry := range entries {
		out = append(out, utf16.Encode([]rune(entry))...)
		out = append(out, 0)
	}
	out = append(out, 0)
	if len(out) == 1 {
		out = append(out, 0)
	}
	return out, nil
}

// processHandles is the minimal handle set Start needs.
type processHandles struct {
	process windows.Handle
	thread  windows.Handle
	pid     uint32
}

// processSession reads a process's session id.
func processSession(pid uint32, out *uint32) (bool, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	var session uint32
	if err := windows.ProcessIdToSessionId(pid, &session); err != nil {
		return false, err
	}
	*out = session
	return true, nil
}

// equalFoldUTF16 compares a UTF-16 name buffer to an ASCII name, case-folded.
func equalFoldUTF16(buf []uint16, want string) bool {
	if len(want) == 0 {
		return false
	}
	n := 0
	for ; n < len(buf) && buf[n] != 0; n++ {
	}
	if n != len(want) {
		return false
	}
	for i := 0; i < n; i++ {
		c := buf[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		w := want[i]
		if w >= 'A' && w <= 'Z' {
			w += 'a' - 'A'
		}
		if byte(c) != w {
			return false
		}
	}
	return true
}
