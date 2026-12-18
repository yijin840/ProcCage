//go:build windows

package transparent

import (
	"bytes"
	"fmt"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	pbProxyHTTP   = 0
	pbProxySOCKS5 = 1

	pbActionProxy  = 0
	pbActionDirect = 1
	pbActionBlock  = 2

	pbProtoTCP  = 0
	pbProtoUDP  = 1
	pbProtoBOTH = 2

	pbFlowsMax = 400
)

// pbFlow matches C struct PB_FLOW (x64 Windows alignment = 168 bytes).
type pbFlow struct {
	ID            uint64
	PID           uint32
	ProxyConfigID uint32
	RuleID        uint32
	AgeMS         uint32
	Sent          uint64
	Received      uint64
	Port          uint16
	IsUDP         uint8
	IsIPv6        uint8
	Dest          [16]byte
	Name          [40]byte
	Host          [64]byte
	_             [4]byte
}

// Core wraps the customized ProxyBridgeCore.dll loaded from an explicit directory.
type Core struct {
	dll *windows.DLL

	addProxyConfig        *windows.Proc
	editProxyConfig       *windows.Proc
	deleteProxyConfig     *windows.Proc
	addRule               *windows.Proc
	deleteRule            *windows.Proc
	start                 *windows.Proc
	stop                  *windows.Proc
	getFlows              *windows.Proc
	setTrafficLogging     *windows.Proc
	setLogCallback        *windows.Proc
	setLocalProxyRedirect *windows.Proc
	setExcludedPid        *windows.Proc
	setRelayPorts         *windows.Proc
	resetSessions         *windows.Proc

	logCb uintptr
}

var kernel32DLL = windows.NewLazySystemDLL("kernel32.dll")
var procSetDllDirectoryW = kernel32DLL.NewProc("SetDllDirectoryW")

// LoadCore loads ProxyBridgeCore.dll strictly from dllDir.
func LoadCore(dllDir string) (*Core, error) {
	absDir, err := filepath.Abs(dllDir)
	if err != nil {
		return nil, fmt.Errorf("invalid dll dir: %w", err)
	}
	dirPtr, err := windows.UTF16PtrFromString(absDir)
	if err != nil {
		return nil, err
	}
	procSetDllDirectoryW.Call(uintptr(unsafe.Pointer(dirPtr)))

	dllPath := filepath.Join(absDir, "ProxyBridgeCore.dll")
	dll, err := windows.LoadDLL(dllPath)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", dllPath, err)
	}

	c := &Core{dll: dll}
	load := func(name string) (*windows.Proc, error) {
		p, e := dll.FindProc(name)
		if e != nil {
			return nil, fmt.Errorf("missing export %s: %w", name, e)
		}
		return p, nil
	}
	if c.addProxyConfig, err = load("ProxyBridge_AddProxyConfig"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.editProxyConfig, err = load("ProxyBridge_EditProxyConfig"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.deleteProxyConfig, err = load("ProxyBridge_DeleteProxyConfig"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.addRule, err = load("ProxyBridge_AddRule"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.deleteRule, err = load("ProxyBridge_DeleteRule"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.start, err = load("ProxyBridge_Start"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.stop, err = load("ProxyBridge_Stop"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.getFlows, err = load("ProxyBridge_GetFlows"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.setTrafficLogging, err = load("ProxyBridge_SetTrafficLoggingEnabled"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.setLogCallback, err = load("ProxyBridge_SetLogCallback"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.setLocalProxyRedirect, err = load("ProxyBridge_SetLocalProxyRedirect"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.setExcludedPid, err = load("ProxyBridge_SetExcludedPid"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.setRelayPorts, err = load("ProxyBridge_SetRelayPorts"); err != nil {
		dll.Release()
		return nil, err
	}
	if c.resetSessions, err = load("ProxyBridge_ResetSessions"); err != nil {
		dll.Release()
		return nil, err
	}
	c.setTrafficLogging.Call(0)
	return c, nil
}

func cstr(s string) (*byte, error) {
	return syscall.BytePtrFromString(s)
}

func (c *Core) SetLogFunc(fn func(string)) {
	if fn == nil {
		c.setLogCallback.Call(0)
		return
	}
	c.logCb = syscall.NewCallbackCDecl(func(ptr *byte) uintptr {
		if ptr == nil {
			return 0
		}
		fn(windows.BytePtrToString(ptr))
		return 0
	})
	c.setLogCallback.Call(c.logCb)
}

func (c *Core) AddSocks5Proxy(host string, port uint16, sendDomain bool) (uint32, error) {
	hp, err := cstr(host)
	if err != nil {
		return 0, err
	}
	empty, _ := cstr("")
	sd := uintptr(0)
	if sendDomain {
		sd = 1
	}
	r, _, _ := c.addProxyConfig.Call(
		uintptr(pbProxySOCKS5),
		uintptr(unsafe.Pointer(hp)),
		uintptr(port),
		uintptr(unsafe.Pointer(empty)),
		uintptr(unsafe.Pointer(empty)),
		sd,
	)
	if r == 0 {
		return 0, fmt.Errorf("ProxyBridge_AddProxyConfig failed")
	}
	return uint32(r), nil
}

func (c *Core) EditSocks5Proxy(id uint32, host string, port uint16, sendDomain bool) error {
	hp, err := cstr(host)
	if err != nil {
		return err
	}
	empty, _ := cstr("")
	sd := uintptr(0)
	if sendDomain {
		sd = 1
	}
	r, _, _ := c.editProxyConfig.Call(
		uintptr(id),
		uintptr(pbProxySOCKS5),
		uintptr(unsafe.Pointer(hp)),
		uintptr(port),
		uintptr(unsafe.Pointer(empty)),
		uintptr(unsafe.Pointer(empty)),
		sd,
	)
	if r == 0 {
		return fmt.Errorf("ProxyBridge_EditProxyConfig failed")
	}
	return nil
}

func (c *Core) AddRule(processPattern string, action int, proxyConfigID uint32, localhostViaProxy bool) (uint32, error) {
	pp, err := cstr(processPattern)
	if err != nil {
		return 0, err
	}
	star, _ := cstr("*")
	lh := uintptr(0)
	if localhostViaProxy {
		lh = 1
	}
	r, _, _ := c.addRule.Call(
		uintptr(unsafe.Pointer(pp)),
		uintptr(unsafe.Pointer(star)),
		uintptr(unsafe.Pointer(star)),
		uintptr(unsafe.Pointer(star)),
		uintptr(pbProtoBOTH),
		uintptr(action),
		uintptr(proxyConfigID),
		lh,
	)
	if r == 0 {
		return 0, fmt.Errorf("ProxyBridge_AddRule failed for %s", processPattern)
	}
	return uint32(r), nil
}

func (c *Core) DeleteRule(id uint32) bool {
	r, _, _ := c.deleteRule.Call(uintptr(id))
	return r != 0
}

func (c *Core) SetLocalProxyRedirect(clashPort, dedicatedPort uint16) {
	c.setLocalProxyRedirect.Call(uintptr(clashPort), uintptr(dedicatedPort))
}

func (c *Core) SetExcludedPID(pid uint32) {
	c.setExcludedPid.Call(uintptr(pid))
}

func (c *Core) SetRelayPorts(tcpPort, udpPort uint16) {
	c.setRelayPorts.Call(uintptr(tcpPort), uintptr(udpPort))
}

func (c *Core) ResetSessions() {
	c.resetSessions.Call()
}

func (c *Core) Start() error {
	r, _, _ := c.start.Call()
	if r == 0 {
		return fmt.Errorf("ProxyBridge_Start failed (WinDivert open or relay bind error)")
	}
	return nil
}

func (c *Core) Stop() bool {
	r, _, _ := c.stop.Call()
	return r != 0
}

func (c *Core) GetFlows() []FlowItem {
	buf := make([]pbFlow, pbFlowsMax)
	r, _, _ := c.getFlows.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	n := int(r)
	if n > len(buf) {
		n = len(buf)
	}
	out := make([]FlowItem, 0, n)
	for i := 0; i < n; i++ {
		f := buf[i]
		out = append(out, FlowItem{
			ID:       f.ID,
			PID:      f.PID,
			Port:     f.Port,
			IsUDP:    f.IsUDP != 0,
			IsIPv6:   f.IsIPv6 != 0,
			Process:  cBytesToString(f.Name[:]),
			Host:     cBytesToString(f.Host[:]),
			Sent:     f.Sent,
			Received: f.Received,
		})
	}
	return out
}

// CheckDriverIdle must run after Stop and before unloading the native library.
func (c *Core) CheckDriverIdle() error {
	probe, err := c.dll.FindProc("ProxyBridge_CheckDriverIdle")
	if err != nil {
		return err
	}
	if code, _, _ := probe.Call(); code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

func (c *Core) Close() {
	if c == nil || c.dll == nil {
		return
	}
	c.Stop()
	c.setLogCallback.Call(0)
	_ = c.dll.Release()
	c.dll = nil
}

func cBytesToString(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		return string(b[:idx])
	}
	return string(b)
}
