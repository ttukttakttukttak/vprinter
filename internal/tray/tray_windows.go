//go:build windows

package tray

import (
	"context"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"vprinter/internal/config"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	shell32              = syscall.NewLazyDLL("shell32.dll")
	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostMessageW     = user32.NewProc("PostMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procCreatePopupMenu  = user32.NewProc("CreatePopupMenu")
	procAppendMenuW      = user32.NewProc("AppendMenuW")
	procTrackPopupMenu   = user32.NewProc("TrackPopupMenu")
	procDestroyMenu      = user32.NewProc("DestroyMenu")
	procGetCursorPos     = user32.NewProc("GetCursorPos")
	procSetForegroundWnd = user32.NewProc("SetForegroundWindow")
	procCreateIconInd    = user32.NewProc("CreateIconIndirect")
	procDestroyIcon      = user32.NewProc("DestroyIcon")
	procLoadIconW        = user32.NewProc("LoadIconW")
	procLoadImageW       = user32.NewProc("LoadImageW")
	procGetSysMetrics    = user32.NewProc("GetSystemMetrics")
	procGetSysMetricsDpi = user32.NewProc("GetSystemMetricsForDpi")
	procGetDpiForSystem  = user32.NewProc("GetDpiForSystem")
	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")
	procCreateBitmap     = gdi32.NewProc("CreateBitmap")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
)

const (
	wmDestroy       = 0x0002
	wmCommand       = 0x0111
	wmClose         = 0x0010
	wmUser          = 0x0400
	wmTrayCallback  = wmUser + 20
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B
	ninBalloonClick = wmUser + 5

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010
	niifInfo   = 0x00000001

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmReturnCmd   = 0x0100

	idiApplication = 32512
)

const (
	cmdOpenUI        = 1001
	cmdOpenSaveDir   = 1002
	cmdTestPrint     = 1003
	cmdResetSpooler  = 1004
	cmdFmtPDF        = 1010
	cmdFmtJPG        = 1011
	cmdFmtPNG        = 1012
	cmdFmtPDFImage   = 1013
	cmdFmtPDFAndJPG  = 1014
	cmdToggleSaveAsk = 1020
	cmdToggleCombine = 1021
	cmdExit          = 1099
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type point struct {
	x, y int32
}

type msgW struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type iconInfo struct {
	fIcon    int32
	xHotspot uint32
	yHotspot uint32
	hbmMask  uintptr
	hbmColor uintptr
}

// notifyIconDataW matches NOTIFYICONDATAW on 64-bit Windows.
type notifyIconDataW struct {
	cbSize           uint32
	_                uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	_                uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

// Manager runs the Win32 system tray icon and popup menu loop.
type Manager struct {
	cb   Callbacks
	mu   sync.Mutex
	hwnd uintptr
	icon uintptr
}

var activeTray *Manager

// Start initializes a background Win32 message thread with a system tray icon until ctx is canceled.
func Start(ctx context.Context, tip string, cb Callbacks) *Manager {
	m := &Manager{cb: cb}
	activeTray = m
	ready := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("VPrinterTrayHiddenWindowClass")

		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   syscall.NewCallback(trayWndProc),
			hInstance:     hInst,
			lpszClassName: clsName,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		winTitle, _ := syscall.UTF16PtrFromString("VPrinter")
		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(clsName)),
			uintptr(unsafe.Pointer(winTitle)),
			0,
			0, 0, 0, 0,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			close(ready)
			return
		}

		hIcon := loadHighDPITrayIcon(hInst)
		if hIcon == 0 {
			hIcon = createPrinterTrayIcon()
		}
		if hIcon == 0 {
			hIcon, _, _ = procLoadIconW.Call(0, uintptr(idiApplication))
		}

		m.mu.Lock()
		m.hwnd = hwnd
		m.icon = hIcon
		m.mu.Unlock()

		var nid notifyIconDataW
		nid.cbSize = uint32(unsafe.Sizeof(nid))
		nid.hWnd = hwnd
		nid.uID = 1
		nid.uFlags = nifMessage | nifIcon | nifTip
		nid.uCallbackMessage = wmTrayCallback
		nid.hIcon = hIcon
		copyUTF16Fixed(nid.szTip[:], tip)

		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		close(ready)

		go func() {
			<-ctx.Done()
			procPostMessageW.Call(hwnd, wmClose, 0, 0)
		}()

		var msg msgW
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}

		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
		if hIcon != 0 {
			procDestroyIcon.Call(hIcon)
		}
	}()

	<-ready
	return m
}

// ShowBalloon displays a Windows system tray toast notification.
func (m *Manager) ShowBalloon(title, info string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	hwnd := m.hwnd
	m.mu.Unlock()
	if hwnd == 0 {
		return
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	nid.uFlags = nifInfo
	nid.dwInfoFlags = niifInfo
	copyUTF16Fixed(nid.szInfoTitle[:], title)
	copyUTF16Fixed(nid.szInfo[:], info)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	t := activeTray
	switch msg {
	case wmTrayCallback:
		ev := uint32(lParam & 0xFFFF)
		switch ev {
		case wmLButtonDblClk, wmLButtonUp, ninBalloonClick:
			if t != nil && t.cb.OnOpenUI != nil {
				go t.cb.OnOpenUI()
			}
		case wmRButtonUp, wmContextMenu:
			if t != nil {
				t.showContextMenu(hwnd)
			}
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func (m *Manager) showContextMenu(hwnd uintptr) {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	var st MenuState
	if m.cb.GetState != nil {
		st = m.cb.GetState()
	}

	addItem := func(flags uintptr, id uintptr, label string) {
		p, _ := syscall.UTF16PtrFromString(label)
		procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(p)))
	}
	addSep := func() {
		procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	}
	chk := func(cond bool) uintptr {
		if cond {
			return mfString | mfChecked
		}
		return mfString
	}

	if st.ListenSummary != "" {
		addItem(mfString|mfGrayed, 0, "● "+st.ListenSummary)
		addSep()
	}
	addItem(mfString, cmdOpenUI, "관리 화면 열기")
	addItem(mfString, cmdOpenSaveDir, "저장 폴더 열기")
	addItem(mfString, cmdTestPrint, "시험 인쇄 보내기")
	addItem(mfString, cmdResetSpooler, "인쇄 대기열 강제 초기화 (취소 안 될 때)")
	addSep()
	addItem(chk(st.ActiveFormat == config.FormatPDF), cmdFmtPDF, "출력 형식: PDF (표준 벡터)")
	addItem(chk(st.ActiveFormat == config.FormatJPG), cmdFmtJPG, "출력 형식: JPG 이미지")
	addItem(chk(st.ActiveFormat == config.FormatPNG), cmdFmtPNG, "출력 형식: PNG 이미지")
	addItem(chk(st.ActiveFormat == config.FormatPDFImage), cmdFmtPDFImage, "출력 형식: 이미지 PDF")
	addItem(chk(st.ActiveFormat == config.FormatPDFAndJPG), cmdFmtPDFAndJPG, "출력 형식: PDF + JPG 동시")
	addSep()
	addItem(chk(st.SaveAsk), cmdToggleSaveAsk, "다른 이름으로 저장 대화상자")
	addItem(chk(st.CombineMode), cmdToggleCombine, "병합 모드 (여러 인쇄 합본)")
	addSep()
	addItem(mfString, cmdExit, "프로그램 종료")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWnd.Call(hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmRightButton|tpmBottomAlign|tpmReturnCmd,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		hwnd,
		0,
	)

	switch cmd {
	case cmdOpenUI:
		if m.cb.OnOpenUI != nil {
			go m.cb.OnOpenUI()
		}
	case cmdOpenSaveDir:
		if m.cb.OnOpenSaveDir != nil {
			go m.cb.OnOpenSaveDir()
		}
	case cmdTestPrint:
		if m.cb.OnTestPrint != nil {
			go m.cb.OnTestPrint()
		}
	case cmdResetSpooler:
		if m.cb.OnResetSpooler != nil {
			go m.cb.OnResetSpooler()
		}
	case cmdFmtPDF:
		if m.cb.OnSelectFormat != nil {
			go m.cb.OnSelectFormat(config.FormatPDF)
		}
	case cmdFmtJPG:
		if m.cb.OnSelectFormat != nil {
			go m.cb.OnSelectFormat(config.FormatJPG)
		}
	case cmdFmtPNG:
		if m.cb.OnSelectFormat != nil {
			go m.cb.OnSelectFormat(config.FormatPNG)
		}
	case cmdFmtPDFImage:
		if m.cb.OnSelectFormat != nil {
			go m.cb.OnSelectFormat(config.FormatPDFImage)
		}
	case cmdFmtPDFAndJPG:
		if m.cb.OnSelectFormat != nil {
			go m.cb.OnSelectFormat(config.FormatPDFAndJPG)
		}
	case cmdToggleSaveAsk:
		if m.cb.OnToggleSaveAsk != nil {
			go m.cb.OnToggleSaveAsk()
		}
	case cmdToggleCombine:
		if m.cb.OnToggleCombine != nil {
			go m.cb.OnToggleCombine()
		}
	case cmdExit:
		if m.cb.OnExit != nil {
			go m.cb.OnExit()
		}
	}
}

func copyUTF16Fixed(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u16) >= len(dst) {
		copy(dst, u16[:len(dst)-1])
		dst[len(dst)-1] = 0
		return
	}
	copy(dst, u16)
}

// loadHighDPITrayIcon loads the embedded multi-resolution RT_GROUP_ICON (ID 1) at the exact
// 4K/High-DPI physical pixel metrics of the Windows system tray.
func loadHighDPITrayIcon(hInst uintptr) uintptr {
	const (
		imageIcon  = 1
		smCxSmIcon = 49
		smCySmIcon = 50
	)
	cx, cy := uintptr(32), uintptr(32)
	if procGetDpiForSystem.Find() == nil && procGetSysMetricsDpi.Find() == nil {
		dpi, _, _ := procGetDpiForSystem.Call()
		if dpi > 0 {
			w, _, _ := procGetSysMetricsDpi.Call(smCxSmIcon, dpi)
			h, _, _ := procGetSysMetricsDpi.Call(smCySmIcon, dpi)
			if w >= 16 && h >= 16 {
				cx, cy = w, h
			}
		}
	} else {
		w, _, _ := procGetSysMetrics.Call(smCxSmIcon)
		h, _, _ := procGetSysMetrics.Call(smCySmIcon)
		if w >= 16 && h >= 16 {
			cx, cy = w, h
		}
	}
	hIcon, _, _ := procLoadImageW.Call(hInst, 1, imageIcon, cx, cy, 0)
	return hIcon
}

// createPrinterTrayIcon renders a crisp 64x64 32-bit BGRA printer+PDF icon in memory as fallback.
func createPrinterTrayIcon() uintptr {
	const w, h = 32, 32
	pixels := make([]uint32, w*h)

	setPx := func(x, y int, r, g, b, a uint8) {
		if x < 0 || x >= w || y < 0 || y >= h {
			return
		}
		pixels[y*w+x] = uint32(a)<<24 | uint32(r)<<16 | uint32(g)<<8 | uint32(b)
	}
	fillRect := func(x0, y0, x1, y1 int, r, g, b, a uint8) {
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				setPx(x, y, r, g, b, a)
			}
		}
	}

	// Rounded blue background badge (#2563EB)
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			// Trim 2px corners
			if (x <= 2 && y <= 2) || (x >= w-3 && y <= 2) || (x <= 2 && y >= h-3) || (x >= w-3 && y >= h-3) {
				continue
			}
			setPx(x, y, 37, 99, 235, 255)
		}
	}
	// Top paper sheet (white)
	fillRect(9, 4, 22, 11, 248, 250, 252, 255)
	// Printer body (dark slate / white)
	fillRect(5, 11, 26, 21, 255, 255, 255, 255)
	fillRect(7, 13, 24, 15, 30, 41, 59, 255)
	// Status LED (green)
	fillRect(22, 13, 24, 15, 34, 197, 94, 255)
	// Output page emerging at bottom with red/sky document lines
	fillRect(9, 18, 22, 27, 241, 245, 249, 255)
	fillRect(11, 20, 20, 21, 239, 68, 68, 255)
	fillRect(11, 23, 18, 24, 56, 189, 248, 255)

	hbmColor, _, _ := procCreateBitmap.Call(w, h, 1, 32, uintptr(unsafe.Pointer(&pixels[0])))
	if hbmColor == 0 {
		return 0
	}
	defer procDeleteObject.Call(hbmColor)

	maskBytes := make([]byte, (w*h)/8)
	hbmMask, _, _ := procCreateBitmap.Call(w, h, 1, 1, uintptr(unsafe.Pointer(&maskBytes[0])))
	if hbmMask == 0 {
		return 0
	}
	defer procDeleteObject.Call(hbmMask)

	ii := iconInfo{
		fIcon:    1,
		hbmMask:  hbmMask,
		hbmColor: hbmColor,
	}
	hIcon, _, _ := procCreateIconInd.Call(uintptr(unsafe.Pointer(&ii)))
	return hIcon
}
