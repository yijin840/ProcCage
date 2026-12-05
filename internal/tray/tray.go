package tray

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tray is a Win32 notification-area icon with a native right-click menu.
//
// The menu has exactly three entries by design: open, settings, quit. Adding
// per-application actions here would duplicate the main window while being
// harder to review, so the tray stays a launcher, not a control surface.
type Tray struct {
	hwnd    windows.Handle
	icon    windows.Handle
	onClick func()
	onOpen  func()
	onPrefs func()
	onQuit  func()
	running bool
}

const (
	wmAppTray       = 0x8000
	wmCommand       = 0x0111
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmDestroy       = 0x0002
	idiApplication  = 32512

	// Command ids for the three menu entries.
	cmdOpen  = 1001
	cmdPrefs = 1002
	cmdQuit  = 1003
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
	procCreatePopup   = user32DLL.NewProc("CreatePopupMenu")
	procAppendMenu    = user32DLL.NewProc("AppendMenuW")
	procTrackPopup    = user32DLL.NewProc("TrackPopupMenu")
	procDestroyMenu   = user32DLL.NewProc("DestroyMenu")
	procSetForeground = user32DLL.NewProc("SetForegroundWindow")
	procGetCursorPos  = user32DLL.NewProc("GetCursorPos")
)

// New creates a tray icon. onClick fires on left click (and double click),
// onOpen/onPrefs/onQuit are the three menu entries.
func New(onClick, onOpen, onPrefs, onQuit func()) *Tray {
	return &Tray{onClick: onClick, onOpen: onOpen, onPrefs: onPrefs, onQuit: onQuit}
}

// Run creates the hidden message window and pumps messages. Call in a goroutine.
func (t *Tray) Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	className, _ := windows.UTF16PtrFromString("ProcCageTrayClass")
	windowName, _ := windows.UTF16PtrFromString("ProcCageTray")

	instance, _, _ := procGetModule.Call(0)
	hIcon, _, _ := procLoadIcon.Call(instance, 3)
	if hIcon == 0 {
		hIcon, _, _ = procLoadIcon.Call(0, idiApplication)
	}
	t.icon = windows.Handle(hIcon)

	wndProc := windows.NewCallback(func(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
		switch msg {
		case wmAppTray:
			switch lParam {
			case wmLButtonUp, wmLButtonDblClk:
				if t.onClick != nil {
					t.onClick()
				}
			case wmRButtonUp:
				t.showMenu()
			}
			return 0
		case wmCommand:
			switch wParam & 0xFFFF {
			case cmdOpen:
				if t.onOpen != nil {
					t.onOpen()
				}
			case cmdPrefs:
				if t.onPrefs != nil {
					t.onPrefs()
				}
			case cmdQuit:
				if t.onQuit != nil {
					t.onQuit()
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

	hInstance := windows.Handle(instance)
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
		Style:         0,
		WndProc:       wndProc,
		HInstance:     hInstance,
		HIcon:         t.icon,
		LpszClassName: className,
	}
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

// showMenu builds and tracks the three-entry context menu.
//
// The menu is created per invocation and destroyed afterwards: sharing one menu
// object across clicks is the usual source of stale check marks and of the menu
// failing to appear after the window was hidden.
func (t *Tray) showMenu() {
	menu, _, _ := procCreatePopup.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	add := func(flags uintptr, id uintptr, text string) {
		p, _ := windows.UTF16PtrFromString(text)
		procAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
	}
	const (
		mfString = 0x0000
		mfSep    = 0x0800
	)
	add(mfString, cmdOpen, "打开主界面")
	add(mfString, cmdPrefs, "设置")
	add(mfSep, 0, "")
	add(mfString, cmdQuit, "退出 ProcCage")

	type point struct{ X, Y int32 }
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	// SetForegroundWindow is required, not cosmetic: without it the menu does
	// not dismiss when the user clicks elsewhere.
	procSetForeground.Call(uintptr(t.hwnd))
	const (
		tpmLeftAlign = 0x0000
		tpmRightBtn  = 0x0002
		tpmReturnCmd = 0x0100
	)
	cmd, _, _ := procTrackPopup.Call(menu, tpmLeftAlign|tpmRightBtn|tpmReturnCmd,
		uintptr(pt.X), uintptr(pt.Y), 0, uintptr(t.hwnd), 0)
	if cmd != 0 {
		switch cmd {
		case cmdOpen:
			if t.onOpen != nil {
				t.onOpen()
			}
		case cmdPrefs:
			if t.onPrefs != nil {
				t.onPrefs()
			}
		case cmdQuit:
			if t.onQuit != nil {
				t.onQuit()
			}
		}
	}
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

func (t *Tray) addIcon() error    { return t.notify(nimAdd, "ProcCage") }
func (t *Tray) removeIcon() error { return t.notify(nimDelete, "") }

// SetTip updates the tooltip.
func (t *Tray) SetTip(text string) { _ = t.notify(nimModify, text) }

// Stop removes the icon and destroys the hidden window.
func (t *Tray) Stop() {
	if t.running && t.hwnd != 0 {
		procDestroyWin.Call(uintptr(t.hwnd))
	}
}