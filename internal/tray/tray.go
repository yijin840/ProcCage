package tray

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tray 纯 Go Win32 托盘图标（不依赖 cgo / systray）
type Tray struct {
	hwnd     windows.Handle
	icon     windows.Handle
	onClick  func()
	onDouble func()
	running  bool
}

const (
	wmAppTray       = 0x8000
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmDestroy       = 0x0002
	idiApplication  = 32512
)

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	user32DLL         = windows.NewLazySystemDLL("user32.dll")
	shell32DLL        = windows.NewLazySystemDLL("shell32.dll")
	procShellNotify   = shell32DLL.NewProc("Shell_NotifyIconW")
	procLoadIcon      = user32DLL.NewProc("LoadIconW")
	procRegisterClass = user32DLL.NewProc("RegisterClassExW")
	procCreateWindow  = user32DLL.NewProc("CreateWindowExW")
	procDefWindowProc = user32DLL.NewProc("DefWindowProcW")
	procGetMessage    = user32DLL.NewProc("GetMessageW")
	procTranslateMsg  = user32DLL.NewProc("TranslateMessage")
	procDispatchMsg   = user32DLL.NewProc("DispatchMessageW")
	procDestroyWin    = user32DLL.NewProc("DestroyWindow")
	procGetModule     = kernel32.NewProc("GetModuleHandleW")
)

// New 创建托盘，onClick 左键单击/右键，onDouble 双击
func New(onClick, onDouble func()) *Tray {
	return &Tray{onClick: onClick, onDouble: onDouble}
}

// Run 在 goroutine 调用；创建隐藏窗口接收托盘消息并跑消息循环
func (t *Tray) Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	className, _ := windows.UTF16PtrFromString("ProcCageTrayClass")
	windowName, _ := windows.UTF16PtrFromString("ProcCageTray")

	instance, _, _ := procGetModule.Call(0)
	// Wails embeds the application icon with resource identifier 3.
	hIcon, _, _ := procLoadIcon.Call(instance, 3)
	if hIcon == 0 {
		hIcon, _, _ = procLoadIcon.Call(0, idiApplication)
	}
	t.icon = windows.Handle(hIcon)

	wndProc := windows.NewCallback(func(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
		switch msg {
		case wmAppTray:
			switch lParam {
			case wmLButtonUp, wmRButtonUp:
				if t.onClick != nil {
					t.onClick()
				}
			case wmLButtonDblClk:
				if t.onDouble != nil {
					t.onDouble()
				}
			}
			return 0
		case wmDestroy:
			_ = t.removeIcon()
			return 0
		}
		r, _, _ := procDefWindowProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		return r
	})

	hInstanceR, _, _ := procGetModule.Call(0)
	hInstance := windows.Handle(hInstanceR)
	// WNDCLASSEXW 结构体
	wc := struct {
		CbSize        uint32
		Style         uint32
		WndProc       uintptr
		ClsExtra      int32
		WndExtra      int32
		HInstance     windows.Handle
		HIcon         windows.Handle
		HCursor       windows.Handle
		HbrBackground windows.Handle
		LpszMenuName  *uint16
		LpszClassName *uint16
		HIconSm       windows.Handle
	}{
		CbSize: uint32(unsafe.Sizeof(struct {
			CbSize uint32
		}{})), // 下面会用 unsafe.Sizeof(wc) 重算
		Style:         0,
		WndProc:       wndProc,
		HInstance:     hInstance,
		HIcon:         t.icon,
		LpszClassName: className,
	}
	// 正确填写 CbSize（Go 结构体按字段对齐，这里大小即 WNDCLASSEXW）
	*(*uint32)(unsafe.Pointer(&wc)) = uint32(unsafe.Sizeof(wc))

	procRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := procCreateWindow.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowName)),
		0, 0, 0, 0, 0,
		0, 0, uintptr(hInstance), 0,
	)
	t.hwnd = windows.Handle(hwnd)
	t.running = true

	if err := t.addIcon(); err != nil {
		return err
	}

	type msgStruct struct {
		Hwnd    windows.Handle
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		PtX     int32
		PtY     int32
	}
	var msg msgStruct
	for {
		r, _, err := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if r == 0 || r == 4294967295 {
			if r == 4294967295 {
				return err
			}
			break
		}
		procTranslateMsg.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMsg.Call(uintptr(unsafe.Pointer(&msg)))
	}
	return nil
}

// NOTIFYICONDATAW
type notifyIconData struct {
	CbSize           uint32
	HWnd             windows.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
}

const (
	nifMessage = 0x0001
	nifIcon    = 0x0002
	nifTip     = 0x0004
	nimAdd     = 0x0000
	nimDelete  = 0x0002
	nimModify  = 0x0001
)

func (t *Tray) notify(message uint32, tip string) error {
	var nid notifyIconData
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmAppTray
	nid.HIcon = t.icon
	copy(nid.SzTip[:], windows.StringToUTF16(tip))
	r, _, err := procShellNotify.Call(uintptr(message), uintptr(unsafe.Pointer(&nid)))
	if r == 0 {
		return err
	}
	return nil
}

func (t *Tray) addIcon() error    { return t.notify(nimAdd, "ProcCage - click to open") }
func (t *Tray) removeIcon() error { return t.notify(nimDelete, "") }

func (t *Tray) SetTip(text string) { _ = t.notify(nimModify, text) }

func (t *Tray) Stop() {
	if t.running && t.hwnd != 0 {
		procDestroyWin.Call(uintptr(t.hwnd))
	}
}
