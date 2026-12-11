//go:build windows

package tray

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	trayMsg = 0x8000 + 1

	wmNull          = 0x0000
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmCommand       = 0x0111
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	mfGrayed    = 0x00000001

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080

	idiApplication = 32512
	idiInformation = 32516

	imageIcon    = 1
	lrLoadFromFile = 0x00000010

	gwlpUserData = uintptr(0xFFFFFFFFFFFFFFEB) // -21 on x64
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW   = user32.NewProc("RegisterClassExW")
	procCreateWindowExW    = user32.NewProc("CreateWindowExW")
	procDefWindowProcW     = user32.NewProc("DefWindowProcW")
	procDestroyWindow      = user32.NewProc("DestroyWindow")
	procGetMessageW        = user32.NewProc("GetMessageW")
	procTranslateMessage   = user32.NewProc("TranslateMessage")
	procDispatchMessageW   = user32.NewProc("DispatchMessageW")
	procPostQuitMessage    = user32.NewProc("PostQuitMessage")
	procLoadIconW          = user32.NewProc("LoadIconW")
	procLoadImageW         = user32.NewProc("LoadImageW")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procCreatePopupMenu    = user32.NewProc("CreatePopupMenu")
	procAppendMenuW        = user32.NewProc("AppendMenuW")
	procTrackPopupMenu     = user32.NewProc("TrackPopupMenu")
	procDestroyMenu        = user32.NewProc("DestroyMenu")
	procPostMessageW       = user32.NewProc("PostMessageW")
	procSetWindowLongPtrW  = user32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW  = user32.NewProc("GetWindowLongPtrW")

	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")

	wndProcCallback = syscall.NewCallback(wndProc)
)

type point struct {
	X, Y int32
}

type msgStruct struct {
	Hwnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     syscall.Handle
	HIcon         syscall.Handle
	HCursor       syscall.Handle
	HbrBackground syscall.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       syscall.Handle
}

type notifyIconData struct {
	CbSize            uint32
	HWnd              syscall.Handle
	UID               uint32
	UFlags            uint32
	UCallbackMessage  uint32
	HIcon             syscall.Handle
	SzTip             [128]uint16
	DwState           uint32
	DwStateMask       uint32
	SzInfo            [256]uint16
	UTimeoutOrVersion uint32
	SzInfoTitle       [64]uint16
	DwInfoFlags       uint32
	GuidItem          [16]byte
	HBalloonIcon      syscall.Handle
}

type Options struct {
	Tooltip  string
	IconPath string
	Open     func()
	StopAll  func()
	Quit     func()
}

type Tray struct {
	mu     sync.Mutex
	opts   Options
	nid    notifyIconData
	hwnd   syscall.Handle
	icon   syscall.Handle
	status string
	done   chan struct{}
}

func New(opts Options) (*Tray, error) {
	if opts.Tooltip == "" {
		opts.Tooltip = "倪爆根音频同步 · 运行中"
	}
	t := &Tray{opts: opts, status: opts.Tooltip, done: make(chan struct{})}
	ready := make(chan error, 1)
	go t.run(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Tray) run(ready chan<- error) {
	runtime.LockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("AudioLinkTrayWnd")
	wc := wndClassEx{
		LpfnWndProc:   wndProcCallback,
		HInstance:     syscall.Handle(hInst),
		LpszClassName: className,
	}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		if errno, ok := err.(syscall.Errno); !ok || errno != 1410 { // ERROR_CLASS_ALREADY_EXISTS
			ready <- fmt.Errorf("RegisterClassExW: %v", err)
			close(t.done)
			return
		}
	}

	hwnd, _, err := procCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(className)), 0, 0,
		0, 0, 0, 0, 0, 0, hInst, 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("CreateWindowExW: %v", err)
		close(t.done)
		return
	}
	t.hwnd = syscall.Handle(hwnd)
	procSetWindowLongPtrW.Call(hwnd, gwlpUserData, uintptr(unsafe.Pointer(t)))

	t.icon = loadIcon(t.opts.IconPath)

	nid := notifyIconData{
		HWnd:             t.hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: trayMsg,
		HIcon:            t.icon,
	}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	copyTip(&nid, t.status)
	t.nid = nid
	if r, _, err := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid))); r == 0 {
		ready <- fmt.Errorf("Shell_NotifyIcon(NIM_ADD): %v", err)
		procDestroyWindow.Call(hwnd)
		close(t.done)
		return
	}

	ready <- nil

	var m msgStruct
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&t.nid)))
	close(t.done)
}

func loadIcon(path string) syscall.Handle {
	if path != "" {
		if p, err := syscall.UTF16PtrFromString(path); err == nil {
			if h, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(p)),
				imageIcon, 32, 32, lrLoadFromFile); h != 0 {
				return syscall.Handle(h)
			}
		}
	}
	if h, _, _ := procLoadIconW.Call(0, uintptr(idiApplication)); h != 0 {
		return syscall.Handle(h)
	}
	h, _, _ := procLoadIconW.Call(0, uintptr(idiInformation))
	return syscall.Handle(h)
}

func copyTip(n *notifyIconData, tip string) {
	for i := range n.SzTip {
		n.SzTip[i] = 0
	}
	u := syscall.StringToUTF16(tip)
	if len(u) >= len(n.SzTip) {
		u = u[:len(n.SzTip)-1]
		u = append(u, 0)
	}
	copy(n.SzTip[:], u)
}

func (t *Tray) SetTooltip(s string) {
	if t == nil || s == "" {
		return
	}
	t.mu.Lock()
	t.status = s
	nid := t.nid
	copyTip(&nid, s)
	t.mu.Unlock()
	if nid.HWnd != 0 {
		procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	}
}

func (t *Tray) showMenu() {
	t.mu.Lock()
	status := t.status
	t.mu.Unlock()

	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	appendItem(menu, mfString|mfGrayed, 0, status)
	appendItem(menu, mfSeparator, 0, "")
	appendItem(menu, mfString, 1, "打开控制台")
	appendItem(menu, mfString, 2, "停止全部同步")
	appendItem(menu, mfSeparator, 0, "")
	appendItem(menu, mfString, 3, "退出")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(uintptr(t.hwnd))
	cmd, _, _ := procTrackPopupMenu.Call(menu,
		uintptr(tpmRightButton|tpmReturnCmd|tpmNoNotify),
		uintptr(int64(pt.X)), uintptr(int64(pt.Y)), 0, uintptr(t.hwnd), 0)
	procDestroyMenu.Call(menu)
	procPostMessageW.Call(uintptr(t.hwnd), wmNull, 0, 0)
	if cmd != 0 {
		t.command(int(cmd))
	}
}

func appendItem(menu uintptr, flags, id uintptr, text string) {
	var p *uint16
	if text != "" {
		p, _ = syscall.UTF16PtrFromString(text)
	}
	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
}

func (t *Tray) command(id int) {
	switch id {
	case 1:
		if t.opts.Open != nil {
			go t.opts.Open()
		}
	case 2:
		if t.opts.StopAll != nil {
			go t.opts.StopAll()
		}
	case 3:
		if t.opts.Quit != nil {
			go t.opts.Quit()
		}
	}
}

func (t *Tray) Stop() {
	if t == nil {
		return
	}
	if t.hwnd != 0 {
		procPostMessageW.Call(uintptr(t.hwnd), wmClose, 0, 0)
	}
	select {
	case <-t.done:
	case <-time.After(2 * time.Second):
	}
}

func wndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	v, _, _ := procGetWindowLongPtrW.Call(uintptr(hwnd), gwlpUserData)
	var t *Tray
	if v != 0 {
		t = (*Tray)(unsafe.Pointer(v))
	}

	switch msg {
	case trayMsg:
		if t == nil {
			break
		}
		mouse := uint32(lParam)
		if mouse > 0xFFFF {
			mouse &= 0xFFFF
		}
		switch mouse {
		case wmLButtonUp, wmLButtonDblClk:
			t.command(1)
		case wmRButtonUp, wmContextMenu:
			t.showMenu()
		}
		return 0
	case wmCommand:
		if t != nil {
			t.command(int(wParam & 0xFFFF))
		}
		return 0
	case wmClose:
		if t != nil {
			procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&t.nid)))
		}
		procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return r
}
