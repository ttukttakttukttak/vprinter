//go:build windows

package winprinter

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	shell32              = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
	procShellExecuteExW  = shell32.NewProc("ShellExecuteExW")
	procSHBrowseFolderW  = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathIDListW = shell32.NewProc("SHGetPathFromIDListW")
	procIsUserAnAdmin    = shell32.NewProc("IsUserAnAdmin")
	ole32                = syscall.NewLazyDLL("ole32.dll")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	comdlg32             = syscall.NewLazyDLL("comdlg32.dll")
	procGetSaveFileName  = comdlg32.NewProc("GetSaveFileNameW")
	procGetOpenFileName  = comdlg32.NewProc("GetOpenFileNameW")
	winmm                = syscall.NewLazyDLL("winmm.dll")
	procPlaySoundW       = winmm.NewProc("PlaySoundW")
	procMultiByteToWide  = kernel32.NewProc("MultiByteToWideChar")
	procWaitSingleObject = kernel32.NewProc("WaitForSingleObject")
	procGetExitCodeProc  = kernel32.NewProc("GetExitCodeProcess")
	winspool             = syscall.NewLazyDLL("winspool.drv")
	procEnumPrintersW    = winspool.NewProc("EnumPrintersW")
	procOpenPrinterW     = winspool.NewProc("OpenPrinterW")
	procClosePrinter     = winspool.NewProc("ClosePrinter")
	procEnumJobsW        = winspool.NewProc("EnumJobsW")
	user32               = syscall.NewLazyDLL("user32.dll")
	procGetForeground    = user32.NewProc("GetForegroundWindow")
	procSetForeground    = user32.NewProc("SetForegroundWindow")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procMessageBoxW      = user32.NewProc("MessageBoxW")
	procSetDpiCtx        = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetDPIAware      = user32.NewProc("SetProcessDPIAware")
	shcore               = syscall.NewLazyDLL("shcore.dll")
	procSetDpiAwareness  = shcore.NewProc("SetProcessDpiAwareness")
	advapi32             = syscall.NewLazyDLL("advapi32.dll")
	procOpenProcessToken = advapi32.NewProc("OpenProcessToken")
	procGetTokenInfo     = advapi32.NewProc("GetTokenInformation")
)

const (
	ofnOverwritePrompt = 0x00000002
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnExplorer        = 0x00080000

	bifReturnOnlyFSDirs = 0x00000001
	bifNewDialogStyle   = 0x00000040

	seeMaskNoCloseProcess = 0x00000040
	waitInfinite          = 0xFFFFFFFF

	sndAsync  = 0x0001
	sndMemory = 0x0004

	printerEnumLocal = 0x00000002
)

// EnableHighDPI activates Per-Monitor V2 DPI Awareness so native dialogs (Save As, Folder Picker,
// MessageBox) and system tray menus render crisply at native 4K resolution without bitmap scaling blur.
func EnableHighDPI() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	if procSetDpiCtx.Find() == nil {
		ret, _, _ := procSetDpiCtx.Call(^uintptr(3))
		if ret != 0 {
			return
		}
	}
	// Fallback: PROCESS_PER_MONITOR_DPI_AWARE = 2
	if procSetDpiAwareness.Find() == nil {
		ret, _, _ := procSetDpiAwareness.Call(2)
		if ret == 0 {
			return
		}
	}
	if procSetDPIAware.Find() == nil {
		procSetDPIAware.Call()
	}
}

// IsCurrentProcessAdmin checks if the running process holds an elevated Administrator token
// via TokenElevation (falling back to IsUserAnAdmin).
func IsCurrentProcessAdmin() bool {
	const (
		tokenQuery     = 0x0008
		tokenElevation = 20
	)
	currProc, err := syscall.GetCurrentProcess()
	if err == nil {
		var hToken syscall.Handle
		r1, _, _ := procOpenProcessToken.Call(uintptr(currProc), tokenQuery, uintptr(unsafe.Pointer(&hToken)))
		if r1 != 0 && hToken != 0 {
			defer syscall.CloseHandle(hToken)
			var elevated uint32
			var retLen uint32
			r2, _, _ := procGetTokenInfo.Call(
				uintptr(hToken),
				tokenElevation,
				uintptr(unsafe.Pointer(&elevated)),
				unsafe.Sizeof(elevated),
				uintptr(unsafe.Pointer(&retLen)),
			)
			if r2 != 0 {
				return elevated != 0
			}
		}
	}
	ret, _, _ := procIsUserAnAdmin.Call()
	return ret != 0
}

// ShowMessageBox displays a native Windows modal dialog (essential for -H=windowsgui builds).
func ShowMessageBox(title, message string, isError bool) {
	tPtr, _ := syscall.UTF16PtrFromString(title)
	mPtr, _ := syscall.UTF16PtrFromString(message)
	flags := uintptr(0x00000040) // MB_ICONINFORMATION
	if isError {
		flags = 0x00000010 // MB_ICONERROR
	}
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(mPtr)), uintptr(unsafe.Pointer(tPtr)), flags)
}

// shellExecuteInfoW matches Win32 SHELLEXECUTEINFOW on 64-bit Windows (112 bytes).
type shellExecuteInfoW struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	_              int32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	_              uint32
	hIconOrMonitor uintptr
	hProcess       syscall.Handle
}

// RunElevatedAdminAction writes payload to a temporary file and invokes the current executable
// via Windows UAC ("runas") to perform privileged printer/port management cleanly.
func RunElevatedAdminAction(payload AdminActionPayload) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("실행 파일 경로 확인 실패: %w", err)
	}
	tmpFile, err := os.CreateTemp("", "vprinter_admin_*.json")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	errPath := tmpPath + ".err"
	defer func() {
		_ = os.Remove(tmpPath)
		_ = os.Remove(errPath)
	}()

	data, err := json.Marshal(payload)
	if err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	_ = tmpFile.Close()

	verbPtr, _ := syscall.UTF16PtrFromString("runas")
	filePtr, _ := syscall.UTF16PtrFromString(exe)
	params := fmt.Sprintf(`-admin-action "%s"`, tmpPath)
	paramPtr, _ := syscall.UTF16PtrFromString(params)
	dirPtr, _ := syscall.UTF16PtrFromString(filepath.Dir(exe))

	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoCloseProcess,
		hwnd:         0, // Avoid cross-process HWND UIPI Access Denied
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramPtr,
		lpDirectory:  dirPtr,
		nShow:        0, // SW_HIDE
	}

	ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if ok == 0 {
		// Error 1223 = ERROR_CANCELLED (user clicked "No" on UAC dialog)
		if errno, isErrno := callErr.(syscall.Errno); isErrno && errno == 1223 {
			return errors.New("사용자가 Windows 관리자 권한(UAC) 승인을 취소했습니다")
		}
		// Fallback via PowerShell Start-Process -Verb RunAs
		ps := fmt.Sprintf(`$p = Start-Process -FilePath %s -ArgumentList '-admin-action', %s -Verb RunAs -WindowStyle Hidden -PassThru -Wait; if ($p.ExitCode -ne 0) { exit $p.ExitCode }`,
			psQuote(exe), psQuote(tmpPath))
		if _, psErr := runPowerShell(ps); psErr != nil {
			if errBytes, rErr := os.ReadFile(errPath); rErr == nil && len(errBytes) > 0 {
				return errors.New(strings.TrimSpace(string(errBytes)))
			}
			return fmt.Errorf("관리자 권한(UAC) 실행 실패: %v", callErr)
		}
		return nil
	}
	if sei.hProcess != 0 {
		defer syscall.CloseHandle(sei.hProcess)
		procWaitSingleObject.Call(uintptr(sei.hProcess), uintptr(waitInfinite))
		var exitCode uint32
		procGetExitCodeProc.Call(uintptr(sei.hProcess), uintptr(unsafe.Pointer(&exitCode)))
		if exitCode != 0 {
			if errBytes, rErr := os.ReadFile(errPath); rErr == nil && len(errBytes) > 0 {
				return errors.New(strings.TrimSpace(string(errBytes)))
			}
			return fmt.Errorf("관리자 작업이 오류 코드(%d)로 종료되었습니다", exitCode)
		}
	}
	return nil
}

// openFileNameW matches Win32 OPENFILENAMEW on amd64.
type openFileNameW struct {
	lStructSize       uint32
	_                 uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	_                 uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	_                 uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

type browseInfoW struct {
	hwndOwner      uintptr
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	_              uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
	_              int32
}

var (
	chimeOnce sync.Once
	chimeWAV  []byte
)

// createTopmostOwnerWindow creates an invisible WS_EX_TOPMOST owner window so Save-As and Folder
// dialogs launched from a background process always appear in front of HWP/Chrome/Edge.
func createTopmostOwnerWindow() (uintptr, func()) {
	const (
		wsExTopmost = 0x00000008
		wsExToolWin = 0x00000080
		wsPopup     = 0x80000000
	)
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	title, _ := syscall.UTF16PtrFromString("")
	hwnd, _, _ := procCreateWindowExW.Call(
		wsExTopmost|wsExToolWin,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(title)),
		wsPopup,
		0, 0, 0, 0,
		0, 0, 0, 0,
	)
	if hwnd != 0 {
		procSetForeground.Call(hwnd)
		return hwnd, func() {
			procDestroyWindow.Call(hwnd)
		}
	}
	fg, _, _ := procGetForeground.Call()
	return fg, func() {}
}

// ShowBrowseFolderDialog opens the native Windows Folder Picker dialog and returns (folderPath, ok).
func ShowBrowseFolderDialog(title string) (string, bool) {
	disp := make([]uint16, 260)
	titleU16, _ := syscall.UTF16PtrFromString(title)
	hwnd, cleanup := createTopmostOwnerWindow()
	defer cleanup()

	bi := browseInfoW{
		hwndOwner:      hwnd,
		pszDisplayName: &disp[0],
		lpszTitle:      titleU16,
		ulFlags:        bifReturnOnlyFSDirs | bifNewDialogStyle,
	}
	pidl, _, _ := procSHBrowseFolderW.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", false
	}
	defer procCoTaskMemFree.Call(pidl)

	pathBuf := make([]uint16, 1024)
	ok, _, _ := procSHGetPathIDListW.Call(pidl, uintptr(unsafe.Pointer(&pathBuf[0])))
	if ok == 0 {
		return "", false
	}
	return syscall.UTF16ToString(pathBuf), true
}

// ShowOpenINFDialog opens a native file picker filtered to Windows printer driver .inf files.
func ShowOpenINFDialog(title string) (string, bool) {
	filterStr := "프린터 드라이버 INF (*.inf)\x00*.inf\x00모든 파일 (*.*)\x00*.*\x00\x00"
	fileBuf := make([]uint16, 4096)
	filterU16 := utf16WithNuls(filterStr)
	titleU16, _ := syscall.UTF16PtrFromString(title)
	defExtU16, _ := syscall.UTF16PtrFromString("inf")
	hwnd, cleanup := createTopmostOwnerWindow()
	defer cleanup()

	ofn := openFileNameW{
		lStructSize:  uint32(unsafe.Sizeof(openFileNameW{})),
		hwndOwner:    hwnd,
		lpstrFilter:  &filterU16[0],
		nFilterIndex: 1,
		lpstrFile:    &fileBuf[0],
		nMaxFile:     uint32(len(fileBuf)),
		lpstrTitle:   titleU16,
		flags:        ofnExplorer | ofnPathMustExist | ofnFileMustExist | ofnNoChangeDir,
		lpstrDefExt:  defExtU16,
	}
	ret, _, _ := procGetOpenFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		return "", false
	}
	return syscall.UTF16ToString(fileBuf), true
}

// ShowSaveAsDialog opens the native Windows Save As dialog and returns (selectedPath, saved).
func ShowSaveAsDialog(title, initialDir, defaultFileName, ext string) (string, bool) {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "" {
		ext = "pdf"
	}

	var filterStr string
	switch ext {
	case "pdf":
		filterStr = "PDF 문서 (*.pdf)\x00*.pdf\x00모든 파일 (*.*)\x00*.*\x00\x00"
	case "png":
		filterStr = "PNG 이미지 (*.png)\x00*.png\x00모든 파일 (*.*)\x00*.*\x00\x00"
	case "jpg", "jpeg":
		filterStr = "JPEG 이미지 (*.jpg)\x00*.jpg\x00모든 파일 (*.*)\x00*.*\x00\x00"
	case "bmp":
		filterStr = "BMP 이미지 (*.bmp)\x00*.bmp\x00모든 파일 (*.*)\x00*.*\x00\x00"
	case "tif", "tiff":
		filterStr = "TIFF 이미지 (*.tif)\x00*.tif\x00모든 파일 (*.*)\x00*.*\x00\x00"
	default:
		filterStr = "모든 파일 (*.*)\x00*.*\x00\x00"
	}

	fileBuf := make([]uint16, 4096)
	defName := defaultFileName
	if !strings.HasSuffix(strings.ToLower(defName), "."+ext) {
		defName += "." + ext
	}
	if u16, err := syscall.UTF16FromString(defName); err == nil {
		copy(fileBuf, u16)
	}

	filterU16 := utf16WithNuls(filterStr)
	titleU16, _ := syscall.UTF16PtrFromString(title)
	defExtU16, _ := syscall.UTF16PtrFromString(ext)
	var initDirU16 *uint16
	if initialDir != "" {
		initDirU16, _ = syscall.UTF16PtrFromString(filepath.Clean(initialDir))
	}

	hwnd, cleanup := createTopmostOwnerWindow()
	defer cleanup()

	ofn := openFileNameW{
		lStructSize:     uint32(unsafe.Sizeof(openFileNameW{})),
		hwndOwner:       hwnd,
		lpstrFilter:     &filterU16[0],
		nFilterIndex:    1,
		lpstrFile:       &fileBuf[0],
		nMaxFile:        uint32(len(fileBuf)),
		lpstrInitialDir: initDirU16,
		lpstrTitle:      titleU16,
		flags:           ofnExplorer | ofnOverwritePrompt | ofnPathMustExist | ofnNoChangeDir,
		lpstrDefExt:     defExtU16,
	}

	ret, _, _ := procGetSaveFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if ret == 0 {
		return "", false
	}
	return syscall.UTF16ToString(fileBuf), true
}

func utf16WithNuls(s string) []uint16 {
	runes := []rune(s)
	out := make([]uint16, 0, len(runes)+2)
	for _, r := range runes {
		if r == 0 {
			out = append(out, 0)
		} else {
			out = append(out, uint16(r))
		}
	}
	return out
}

// PlayDingDong plays a pleasant synthesized two-tone "ding-dong" notification chime asynchronously.
func PlayDingDong() {
	chimeOnce.Do(func() {
		chimeWAV = buildDingDongWAV()
	})
	if len(chimeWAV) == 0 {
		return
	}
	procPlaySoundW.Call(
		uintptr(unsafe.Pointer(&chimeWAV[0])),
		0,
		uintptr(sndMemory|sndAsync),
	)
}

func buildDingDongWAV() []byte {
	const sampleRate = 44100
	const totalDur = 0.72
	nSamples := int(float64(sampleRate) * totalDur)
	samples := make([]int16, nSamples)

	addTone := func(startSec, durSec, freq, amp float64) {
		start := int(startSec * sampleRate)
		length := int(durSec * sampleRate)
		for i := 0; i < length && start+i < nSamples; i++ {
			t := float64(i) / sampleRate
			env := math.Exp(-5.5 * t)
			if t < 0.006 {
				env *= t / 0.006
			}
			val := math.Sin(2*math.Pi*freq*t) +
				0.30*math.Sin(2*math.Pi*freq*2*t)*math.Exp(-4*t) +
				0.10*math.Sin(2*math.Pi*freq*3*t)*math.Exp(-7*t)
			s := int(samples[start+i]) + int(val*env*amp*32767.0)
			if s > 32767 {
				s = 32767
			} else if s < -32768 {
				s = -32768
			}
			samples[start+i] = int16(s)
		}
	}

	addTone(0.00, 0.36, 659.25, 0.42)
	addTone(0.22, 0.50, 523.25, 0.45)

	dataSize := uint32(len(samples) * 2)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	_ = binary.Write(&buf, binary.LittleEndian, samples)
	return buf.Bytes()
}

// DecodeCP949 converts Windows Korean ANSI (CP949 / EUC-KR) bytes to UTF-8 string.
func DecodeCP949(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	const cp949 = 949
	n, _, _ := procMultiByteToWide.Call(
		uintptr(cp949),
		0,
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(len(b)),
		0,
		0,
	)
	if n == 0 {
		return string(b)
	}
	wbuf := make([]uint16, n)
	n2, _, _ := procMultiByteToWide.Call(
		uintptr(cp949),
		0,
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(len(b)),
		uintptr(unsafe.Pointer(&wbuf[0])),
		n,
	)
	if n2 == 0 {
		return string(b)
	}
	return syscall.UTF16ToString(wbuf[:n2])
}

type printerInfo4W struct {
	pPrinterName *uint16
	pServerName  *uint16
	attributes   uint32
}

type jobInfo1W struct {
	jobID        uint32
	_            uint32
	pPrinterName *uint16
	pMachineName *uint16
	pUserName    *uint16
	pDocument    *uint16
	pDatatype    *uint16
	pStatus      *uint16
	status       uint32
	priority     uint32
	position     uint32
	totalPages   uint32
	pagesPrinted uint32
	submitted    [8]uint16
}

var (
	spoolMu          sync.Mutex
	lastSpoolDoc     string
	lastSpoolPrinter string
	lastSpoolAt      time.Time
)

// StartSpoolerWatcher monitors Windows Print Spooler in the background so fast print jobs
// still have their original UTF-16 document title and printer name captured.
func StartSpoolerWatcher(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if doc, prn := ActiveSpoolerJobInfo(); doc != "" {
					spoolMu.Lock()
					lastSpoolDoc = doc
					lastSpoolPrinter = prn
					lastSpoolAt = time.Now()
					spoolMu.Unlock()
				}
			}
		}
	}()
}

// RecentSpoolerDocumentName returns the live spooler document name, or a recently observed one (within 15s).
func RecentSpoolerDocumentName() string {
	doc, _ := RecentSpoolerJobInfo()
	return doc
}

// RecentSpoolerJobInfo returns (documentName, printerName) observed live or within 15 seconds.
func RecentSpoolerJobInfo() (string, string) {
	if doc, prn := ActiveSpoolerJobInfo(); doc != "" {
		spoolMu.Lock()
		lastSpoolDoc = doc
		lastSpoolPrinter = prn
		lastSpoolAt = time.Now()
		spoolMu.Unlock()
		return doc, prn
	}
	spoolMu.Lock()
	defer spoolMu.Unlock()
	if lastSpoolDoc != "" && time.Since(lastSpoolAt) <= 15*time.Second {
		return lastSpoolDoc, lastSpoolPrinter
	}
	return "", ""
}

// ActiveSpoolerDocumentName returns the active job's document name.
func ActiveSpoolerDocumentName() string {
	doc, _ := ActiveSpoolerJobInfo()
	return doc
}

// ActiveSpoolerJobInfo queries Windows Print Spooler via winspool.drv (EnumPrintersW + EnumJobsW)
// to recover the original Unicode document name and printer name of an in-flight print job.
func ActiveSpoolerJobInfo() (string, string) {
	var needed, returned uint32
	procEnumPrintersW.Call(uintptr(printerEnumLocal), 0, 4, 0, 0, uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
	if needed == 0 {
		return "", ""
	}
	buf := make([]byte, needed)
	r, _, _ := procEnumPrintersW.Call(uintptr(printerEnumLocal), 0, 4, uintptr(unsafe.Pointer(&buf[0])), uintptr(needed), uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&returned)))
	if r == 0 || returned == 0 {
		return "", ""
	}

	elemSize := unsafe.Sizeof(printerInfo4W{})
	var bestDoc, bestPrn string
	var bestJobID uint32

	for i := uint32(0); i < returned; i++ {
		pi := (*printerInfo4W)(unsafe.Pointer(&buf[uintptr(i)*elemSize]))
		if pi.pPrinterName == nil {
			continue
		}
		prnName := utf16PtrToString(pi.pPrinterName)
		var hPrinter uintptr
		ok, _, _ := procOpenPrinterW.Call(uintptr(unsafe.Pointer(pi.pPrinterName)), uintptr(unsafe.Pointer(&hPrinter)), 0)
		if ok == 0 || hPrinter == 0 {
			continue
		}
		var jNeeded, jReturned uint32
		procEnumJobsW.Call(hPrinter, 0, 32, 1, 0, 0, uintptr(unsafe.Pointer(&jNeeded)), uintptr(unsafe.Pointer(&jReturned)))
		if jNeeded > 0 {
			jBuf := make([]byte, jNeeded)
			jr, _, _ := procEnumJobsW.Call(hPrinter, 0, 32, 1, uintptr(unsafe.Pointer(&jBuf[0])), uintptr(jNeeded), uintptr(unsafe.Pointer(&jNeeded)), uintptr(unsafe.Pointer(&jReturned)))
			if jr != 0 && jReturned > 0 {
				jSize := unsafe.Sizeof(jobInfo1W{})
				for j := uint32(0); j < jReturned; j++ {
					ji := (*jobInfo1W)(unsafe.Pointer(&jBuf[uintptr(j)*jSize]))
					if ji.pDocument != nil {
						doc := strings.TrimSpace(utf16PtrToString(ji.pDocument))
						if doc != "" && ji.jobID >= bestJobID {
							bestJobID = ji.jobID
							bestDoc = doc
							bestPrn = prnName
						}
					}
				}
			}
		}
		procClosePrinter.Call(hPrinter)
	}
	return bestDoc, bestPrn
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	slice := unsafe.Slice(p, 1024)
	n := 0
	for n < len(slice) && slice[n] != 0 {
		n++
	}
	return syscall.UTF16ToString(slice[:n])
}

func shellOpen(verb, target, params string) error {
	vPtr, err := syscall.UTF16PtrFromString(verb)
	if err != nil {
		return err
	}
	tPtr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	var pPtr *uint16
	if params != "" {
		pPtr, err = syscall.UTF16PtrFromString(params)
		if err != nil {
			return err
		}
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(vPtr)),
		uintptr(unsafe.Pointer(tPtr)),
		uintptr(unsafe.Pointer(pPtr)),
		0,
		1,
	)
	if ret <= 32 {
		return callErr
	}
	return nil
}
