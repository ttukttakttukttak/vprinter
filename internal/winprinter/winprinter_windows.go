//go:build windows

package winprinter

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutex = kernel32.NewProc("CreateMutexW")
)

const (
	errorAccessDenied  = 5
	errorAlreadyExists = 183
)

// ErrAlreadyRunning indicates another VPrinter instance holds the single-instance mutex.
var ErrAlreadyRunning = errors.New("이미 VPrinter가 실행 중입니다")

// AcquireSingleInstance acquires a named Win32 mutex so only one instance runs at a time.
func AcquireSingleInstance(name string) (func(), error) {
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, lastErr := procCreateMutex.Call(0, 0, uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		// If an elevated (Admin) instance created the mutex first, a non-admin launch receives ERROR_ACCESS_DENIED (5).
		if errno, ok := lastErr.(syscall.Errno); ok && errno == errorAccessDenied {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("CreateMutexW failed: %w", lastErr)
	}
	if errno, ok := lastErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil, ErrAlreadyRunning
	}
	return func() {
		_ = syscall.CloseHandle(syscall.Handle(h))
	}, nil
}

var (
	sysCacheMu sync.Mutex
	sysCache   SystemInfo
	sysCacheAt time.Time
)

func invalidateSystemCache() {
	sysCacheMu.Lock()
	sysCacheAt = time.Time{}
	sysCacheMu.Unlock()
}

// ClassifyDriver inspects driver name and Windows spooler DataFile/ConfigFile to determine
// whether a printer driver emits PostScript ("PS"), PCL5/PCL-XL ("PCL"), or non-standard streams ("OTHER").
func ClassifyDriver(name, dataFile, configFile string) (string, bool) {
	ln := strings.ToLower(strings.TrimSpace(name))
	ld := strings.ToLower(filepath.Base(strings.TrimSpace(dataFile)))
	lc := strings.ToLower(filepath.Base(strings.TrimSpace(configFile)))

	// Exclude virtual PDF/XPS/OneNote/IPP class drivers explicitly.
	if strings.Contains(ln, "print to pdf") ||
		strings.Contains(ln, "ezpdf") ||
		strings.Contains(ln, "hancom pdf") ||
		strings.Contains(ln, "onenote") ||
		strings.Contains(ln, "xps") ||
		strings.Contains(ln, "virtual print class") ||
		strings.Contains(ln, "universal print class") ||
		strings.Contains(ln, "point and print") ||
		lc == "printconfig.dll" {
		// Exception: Microsoft PS Class Driver / Microsoft PCL6 Class Driver use PrintConfig/V4 or PS5UI.
		if strings.Contains(ln, "ps class driver") || strings.Contains(ln, "postscript") {
			return "PS", true
		}
		if strings.Contains(ln, "pcl") {
			return "PCL", true
		}
		return "OTHER", false
	}

	// PostScript detection (.ppd, ps5ui.dll, pscript, PS in name, MS Publisher)
	if strings.HasSuffix(ld, ".ppd") ||
		lc == "ps5ui.dll" ||
		strings.Contains(lc, "pscript") ||
		strings.Contains(ln, "postscript") ||
		strings.HasSuffix(ln, " ps") ||
		strings.Contains(ln, " ps ") ||
		strings.Contains(ln, "ms publisher") {
		return "PS", true
	}

	// PCL detection (explicit PCL in name, or Unidrv GPD laser driver)
	if strings.Contains(ln, "pcl") ||
		(lc == "unidrvui.dll" && strings.HasSuffix(ld, ".gpd")) {
		return "PCL", true
	}

	return "OTHER", false
}

// DefaultInboxDrivers returns standard Windows inbox PostScript/PCL drivers available via Windows Update / DriverStore.
func DefaultInboxDrivers() []InboxDriverOption {
	return []InboxDriverOption{
		{
			Name:        "MS Publisher Color Printer",
			DriverType:  "PS",
			Description: "Windows 기본 내장 컬러 PostScript 드라이버 (고화질 벡터 PDF·JPG 변환 권장)",
		},
		{
			Name:        "MS Publisher Imagesetter",
			DriverType:  "PS",
			Description: "Windows 기본 내장 출판용 PostScript 드라이버",
		},
		{
			Name:        "Microsoft PS Class Driver",
			DriverType:  "PS",
			Description: "Microsoft 표준 PostScript 클래스 드라이버",
		},
		{
			Name:        "Microsoft PCL6 Class Driver",
			DriverType:  "PCL",
			Description: "Microsoft 표준 PCL6 (PCL-XL) 클래스 드라이버 (GhostPCL 연동)",
		},
	}
}

// ListLocalIPv4s enumerates usable local IPv4 addresses (127.0.0.1 + LAN interfaces).
func ListLocalIPv4s() []string {
	seen := map[string]bool{"127.0.0.1": true}
	ips := []string{"127.0.0.1"}

	addrs, err := net.InterfaceAddrs()
	if err == nil {
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() {
				continue
			}
			s := ip4.String()
			if !seen[s] {
				seen[s] = true
				ips = append(ips, s)
			}
		}
	}
	return ips
}

// GenerateDedicatedLoopbackIP creates a collision-free IPv4 loopback address in 127.24.x.y
// so multiple software IP printers can each have their own distinct IP address.
func GenerateDedicatedLoopbackIP(existingPorts []PortInfo) string {
	used := map[string]bool{"127.0.0.1": true}
	for _, p := range existingPorts {
		if p.HostAddress != "" {
			used[p.HostAddress] = true
		}
	}
	var b [2]byte
	for attempt := 0; attempt < 100; attempt++ {
		_, _ = rand.Read(b[:])
		x := int(b[0]%250) + 2
		y := int(b[1]%250) + 2
		cand := fmt.Sprintf("127.24.%d.%d", x, y)
		if !used[cand] {
			return cand
		}
	}
	return "127.24.10.10"
}

// GetSystemInfo inspects Windows Print Spooler status, printers, TCP/IP ports, and installed drivers.
func GetSystemInfo() SystemInfo {
	info := SystemInfo{
		OS:            runtime.GOOS + "/" + runtime.GOARCH,
		IsAdmin:       IsCurrentProcessAdmin(),
		SpoolerStatus: "Unknown",
		InboxDrivers:  DefaultInboxDrivers(),
		LocalIPs:      ListLocalIPv4s(),
	}

	psScript := `
$spool = (Get-Service -Name Spooler -ErrorAction SilentlyContinue).Status
$ports = @(Get-PrinterPort -ErrorAction SilentlyContinue | Where-Object { $_.PrinterHostAddress } | ForEach-Object {
    [PSCustomObject]@{
        name         = [string]$_.Name
        host_address = [string]$_.PrinterHostAddress
        port_number  = [int]($_.PortNumber)
        protocol     = [string]$_.Protocol
        snmp_enabled = [bool]$_.SNMPEnabled
    }
})
$printers = @(Get-Printer -ErrorAction SilentlyContinue | ForEach-Object {
    [PSCustomObject]@{
        name        = [string]$_.Name
        driver_name = [string]$_.DriverName
        port_name   = [string]$_.PortName
        status      = [string]$_.PrinterStatus
        job_count   = [int]$_.JobCount
    }
})
$drivers = @(Get-PrinterDriver -ErrorAction SilentlyContinue | Where-Object { $_.PrinterEnvironment -like '*x64*' -or -not $_.PrinterEnvironment } | ForEach-Object {
    [PSCustomObject]@{
        name         = [string]$_.Name
        manufacturer = [string]$_.Manufacturer
        data_file    = [string]$_.DataFile
        config_file  = [string]$_.ConfigFile
    }
})
[PSCustomObject]@{
    spooler_status = [string]$spool
    ports          = $ports
    printers       = $printers
    drivers        = $drivers
} | ConvertTo-Json -Depth 4 -Compress
`
	out, err := runPowerShell(psScript)
	if err != nil || strings.TrimSpace(out) == "" {
		return info
	}
	var parsed struct {
		SpoolerStatus string `json:"spooler_status"`
		Ports         []struct {
			Name        string `json:"name"`
			HostAddress string `json:"host_address"`
			PortNumber  int    `json:"port_number"`
			Protocol    string `json:"protocol"`
			SNMPEnabled bool   `json:"snmp_enabled"`
		} `json:"ports"`
		Printers []struct {
			Name       string `json:"name"`
			DriverName string `json:"driver_name"`
			PortName   string `json:"port_name"`
			Status     string `json:"status"`
			JobCount   int    `json:"job_count"`
		} `json:"printers"`
		Drivers []struct {
			Name         string `json:"name"`
			Manufacturer string `json:"manufacturer"`
			DataFile     string `json:"data_file"`
			ConfigFile   string `json:"config_file"`
		} `json:"drivers"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		return info
	}

	if parsed.SpoolerStatus != "" {
		info.SpoolerStatus = parsed.SpoolerStatus
	}

	portMap := make(map[string]PortInfo, len(parsed.Ports))
	for _, pt := range parsed.Ports {
		pi := PortInfo{
			Name:        pt.Name,
			HostAddress: pt.HostAddress,
			PortNumber:  pt.PortNumber,
			Protocol:    strings.ToUpper(pt.Protocol),
			SNMPEnabled: pt.SNMPEnabled,
		}
		info.Ports = append(info.Ports, pi)
		portMap[strings.ToLower(pt.Name)] = pi
	}

	drvTypeMap := make(map[string]string, len(parsed.Drivers))
	seenDrv := make(map[string]bool, len(parsed.Drivers))
	for _, d := range parsed.Drivers {
		if seenDrv[d.Name] {
			continue
		}
		seenDrv[d.Name] = true
		dtype, rec := ClassifyDriver(d.Name, d.DataFile, d.ConfigFile)
		drvTypeMap[strings.ToLower(d.Name)] = dtype
		info.DriverDetails = append(info.DriverDetails, DriverInfo{
			Name:         d.Name,
			Manufacturer: d.Manufacturer,
			DriverType:   dtype,
			DataFile:     filepath.Base(d.DataFile),
			Recommended:  rec,
		})
	}

	// Sort drivers: PS first, then PCL, then OTHER, alphabetically within each group.
	rankType := func(t string) int {
		switch t {
		case "PS":
			return 0
		case "PCL":
			return 1
		default:
			return 2
		}
	}
	sort.Slice(info.DriverDetails, func(i, j int) bool {
		ri, rj := rankType(info.DriverDetails[i].DriverType), rankType(info.DriverDetails[j].DriverType)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(info.DriverDetails[i].Name) < strings.ToLower(info.DriverDetails[j].Name)
	})
	for _, d := range info.DriverDetails {
		info.Drivers = append(info.Drivers, d.Name)
	}

	for _, p := range parsed.Printers {
		dtype := drvTypeMap[strings.ToLower(p.DriverName)]
		if dtype == "" {
			dtype, _ = ClassifyDriver(p.DriverName, "", "")
		}
		pi := PrinterInfo{
			Name:       p.Name,
			DriverName: p.DriverName,
			DriverType: dtype,
			PortName:   p.PortName,
			Status:     p.Status,
			JobCount:   p.JobCount,
		}
		if pt, ok := portMap[strings.ToLower(p.PortName)]; ok {
			pi.HostIP = pt.HostAddress
			pi.PortNumber = pt.PortNumber
			pi.Protocol = pt.Protocol
			pi.SNMPEnabled = pt.SNMPEnabled
			pi.IsIPPrinter = true
		}
		info.Printers = append(info.Printers, pi)
	}

	sysCacheMu.Lock()
	sysCache = info
	sysCacheAt = time.Now()
	sysCacheMu.Unlock()

	return info
}

// FindPrinterByHostIP resolves a Windows printer name whose TCP/IP port targets hostIP (using a short-lived cache).
func FindPrinterByHostIP(hostIP string) string {
	hostIP = strings.TrimSpace(hostIP)
	if hostIP == "" {
		return ""
	}
	sysCacheMu.Lock()
	cached := sysCache
	fresh := time.Since(sysCacheAt) < 20*time.Second
	sysCacheMu.Unlock()
	if !fresh {
		cached = GetSystemInfo()
	}
	for _, p := range cached.Printers {
		if p.IsIPPrinter && p.HostIP == hostIP {
			return p.Name
		}
	}
	return ""
}

// InstallVirtualPrinter configures a Windows Standard TCP/IP Port (RAW 9100 or LPR 515)
// and registers/updates a Windows printer bound to a real PS/PCL printer driver.
// Automatically requests Windows UAC elevation if the current process is not elevated.
func InstallVirtualPrinter(req InstallRequest) error {
	if strings.TrimSpace(req.PrinterName) == "" {
		req.PrinterName = "VPrinter IP Printer"
	}
	req.Protocol = strings.ToUpper(strings.TrimSpace(req.Protocol))
	if req.Protocol != "LPR" {
		req.Protocol = "RAW"
	}
	if strings.TrimSpace(req.HostIP) == "" {
		req.HostIP = "127.0.0.1"
	} else if req.HostIP == "auto_loopback" {
		info := GetSystemInfo()
		req.HostIP = GenerateDedicatedLoopbackIP(info.Ports)
	}
	if net.ParseIP(req.HostIP) == nil {
		return fmt.Errorf("유효하지 않은 IP 주소 형식입니다: %s", req.HostIP)
	}
	if req.PortNumber <= 0 {
		if req.Protocol == "LPR" {
			req.PortNumber = 515
		} else {
			req.PortNumber = 9100
		}
	} else if req.PortNumber > 65535 {
		return fmt.Errorf("유효하지 않은 포트 번호입니다: %d (1~65535)", req.PortNumber)
	}
	if strings.TrimSpace(req.QueueName) == "" {
		req.QueueName = "lp"
	}

	if !IsCurrentProcessAdmin() {
		err := RunElevatedAdminAction(AdminActionPayload{
			Action:     "install_printer",
			InstallReq: req,
		})
		invalidateSystemCache()
		return err
	}
	err := installVirtualPrinterAdmin(req)
	invalidateSystemCache()
	return err
}

func installVirtualPrinterAdmin(req InstallRequest) error {
	if strings.TrimSpace(req.InfPath) != "" {
		if err := installDriverAdmin(req.DriverName, req.InfPath); err != nil {
			return err
		}
	}

	driverName := strings.TrimSpace(req.DriverName)
	if driverName == "" {
		info := GetSystemInfo()
		driverName = pickRecommendedDriver(info.DriverDetails)
		if driverName == "" {
			driverName = "MS Publisher Color Printer"
		}
	}

	safeIP := strings.NewReplacer(".", "_", ":", "_").Replace(req.HostIP)
	portName := strings.TrimSpace(req.PortName)
	if portName == "" {
		if req.Protocol == "LPR" {
			portName = fmt.Sprintf("VPrinter_LPR_%s_%s", safeIP, SanitizePortToken(req.QueueName))
		} else {
			portName = fmt.Sprintf("VPrinter_%s_%d", safeIP, req.PortNumber)
		}
	}

	var portCreationPS string
	if req.Protocol == "LPR" {
		portCreationPS = fmt.Sprintf(`
if (-not (Get-PrinterPort -Name $portName -ErrorAction SilentlyContinue)) {
    Add-PrinterPort -Name $portName -LprHostAddress $hostIP -LprQueueName %s -LprByteCounting
}
`, psQuote(req.QueueName))
	} else if req.SNMPEnabled {
		portCreationPS = `
if (-not (Get-PrinterPort -Name $portName -ErrorAction SilentlyContinue)) {
    Add-PrinterPort -Name $portName -PrinterHostAddress $hostIP -PortNumber $portNum -SNMP 1 -SNMPCommunity 'public'
}
`
	} else {
		portCreationPS = `
if (-not (Get-PrinterPort -Name $portName -ErrorAction SilentlyContinue)) {
    Add-PrinterPort -Name $portName -PrinterHostAddress $hostIP -PortNumber $portNum
}
`
	}

	psScript := buildInstallPrinterScript(portName, req.HostIP, req.PortNumber, req.PrinterName, driverName, portCreationPS)

	out, err := runPowerShell(psScript)
	if err != nil {
		return fmt.Errorf("IP 프린터 구성 실패: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

func buildInstallPrinterScript(portName, hostIP string, portNum int, printerName, driverName, portCreationPS string) string {
	return fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
$portName = %s
$hostIP = %s
$portNum = %d
$printerName = %s
$driverName = %s

if (-not (Get-PrinterDriver -Name $driverName -ErrorAction SilentlyContinue)) {
    Add-PrinterDriver -Name $driverName
}
%s
if (Get-Printer -Name $printerName -ErrorAction SilentlyContinue) {
    Set-Printer -Name $printerName -PortName $portName -DriverName $driverName
} else {
    Add-Printer -Name $printerName -DriverName $driverName -PortName $portName
}
try {
    Set-PrintConfiguration -PrinterName $printerName -Color $true -ErrorAction Stop
} catch {
    # Monochrome-only drivers may reject Color=$true; ignore without failing installation.
}
`, psQuote(portName), psQuote(hostIP), portNum, psQuote(printerName), psQuote(driverName), portCreationPS)
}

// InstallDriver stages an optional .inf package and registers a Windows printer driver.
func InstallDriver(driverName, infPath string) error {
	driverName = strings.TrimSpace(driverName)
	infPath = strings.TrimSpace(infPath)
	if driverName == "" && infPath == "" {
		return errors.New("드라이버 이름 또는 INF 파일 경로를 지정하세요")
	}
	if !IsCurrentProcessAdmin() {
		err := RunElevatedAdminAction(AdminActionPayload{
			Action:     "install_driver",
			DriverName: driverName,
			InfPath:    infPath,
		})
		invalidateSystemCache()
		return err
	}
	err := installDriverAdmin(driverName, infPath)
	invalidateSystemCache()
	return err
}

func installDriverAdmin(driverName, infPath string) error {
	if infPath != "" {
		st, err := os.Stat(infPath)
		if err != nil {
			return fmt.Errorf("INF 파일을 찾을 수 없습니다: %s", infPath)
		}
		if st.IsDir() || !strings.EqualFold(filepath.Ext(infPath), ".inf") {
			return fmt.Errorf("유효한 .inf 드라이버 파일이 아닙니다: %s", infPath)
		}
		cmd := exec.Command("pnputil.exe", "/add-driver", infPath, "/install")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("pnputil 드라이버 패키지 등록 실패: %w (%s)", err, strings.TrimSpace(DecodeCP949(out)))
		}
	}
	if driverName != "" {
		ps := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
if (-not (Get-PrinterDriver -Name %s -ErrorAction SilentlyContinue)) {
    if (%s -ne '') {
        Add-PrinterDriver -Name %s -InfPath %s
    } else {
        Add-PrinterDriver -Name %s
    }
}
`, psQuote(driverName), psQuote(infPath), psQuote(driverName), psQuote(infPath), psQuote(driverName))
		out, err := runPowerShell(ps)
		if err != nil {
			return fmt.Errorf("프린터 드라이버 추가 실패: %w (%s)", err, strings.TrimSpace(out))
		}
	}
	return nil
}

// UninstallVirtualPrinter removes a Windows printer and cleans up its unused VPrinter TCP/IP port.
func UninstallVirtualPrinter(printerName string) error {
	if strings.TrimSpace(printerName) == "" {
		return errors.New("제거할 프린터 이름이 비어 있습니다")
	}
	if !IsCurrentProcessAdmin() {
		err := RunElevatedAdminAction(AdminActionPayload{
			Action:      "uninstall_printer",
			PrinterName: printerName,
		})
		invalidateSystemCache()
		return err
	}
	err := uninstallVirtualPrinterAdmin(printerName)
	invalidateSystemCache()
	return err
}

func uninstallVirtualPrinterAdmin(printerName string) error {
	psScript := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
$p = Get-Printer -Name %s -ErrorAction Stop
$port = $p.PortName
Remove-Printer -Name $p.Name
$stillUsed = @(Get-Printer -ErrorAction SilentlyContinue | Where-Object { $_.PortName -eq $port })
if ($stillUsed.Count -eq 0 -and ($port -like 'VPrinter_*' -or $port -like '127.*')) {
    Remove-PrinterPort -Name $port -ErrorAction SilentlyContinue
}
`, psQuote(printerName))

	out, err := runPowerShell(psScript)
	if err != nil {
		return fmt.Errorf("프린터 제거 실패: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

func validatePortName(portName string) error {
	if portName == "" {
		return errors.New("포트 이름이 비어 있습니다")
	}
	if strings.ContainsAny(portName, "\\/") || strings.Contains(portName, "..") {
		return fmt.Errorf("허용되지 않는 문자가 포함된 포트 이름입니다: %s", portName)
	}
	for _, r := range portName {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("제어 문자가 포함된 포트 이름입니다: %s", portName)
		}
	}
	return nil
}

// DisablePortSNMP turns off "SNMP Status Enabled" on an existing Standard TCP/IP Port so Windows
// never falsely marks the software IP printer as Offline.
func DisablePortSNMP(portName string) error {
	portName = strings.TrimSpace(portName)
	if err := validatePortName(portName); err != nil {
		return err
	}
	if !IsCurrentProcessAdmin() {
		err := RunElevatedAdminAction(AdminActionPayload{
			Action:   "fix_snmp",
			PortName: portName,
		})
		invalidateSystemCache()
		return err
	}
	err := disablePortSNMPAdmin(portName)
	invalidateSystemCache()
	return err
}

func disablePortSNMPAdmin(portName string) error {
	portName = strings.TrimSpace(portName)
	if err := validatePortName(portName); err != nil {
		return err
	}
	psScript := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
$regPath = 'HKLM:\SYSTEM\CurrentControlSet\Control\Print\Monitors\Standard TCP/IP Port\Ports\' + %s
if (-not (Test-Path -LiteralPath $regPath)) {
    throw "표준 TCP/IP 포트 레지스트리를 찾을 수 없습니다: $regPath"
}
Set-ItemProperty -LiteralPath $regPath -Name 'SNMP Enabled' -Value 0 -Type DWord
Restart-Service -Name Spooler -Force
`, psQuote(portName))
	out, err := runPowerShell(psScript)
	if err != nil {
		return fmt.Errorf("포트 SNMP 비활성화 실패: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

// ResetPrintSpooler forcibly stops the Windows Print Spooler service, deletes stuck/uncancellable
// .SPL/.SHD files in System32\spool\PRINTERS, and restarts the Spooler cleanly.
func ResetPrintSpooler() error {
	if !IsCurrentProcessAdmin() {
		err := RunElevatedAdminAction(AdminActionPayload{
			Action: "reset_spooler",
		})
		invalidateSystemCache()
		return err
	}
	err := resetPrintSpoolerAdmin()
	invalidateSystemCache()
	return err
}

func resetPrintSpoolerAdmin() error {
	psScript := `
$ErrorActionPreference = 'Continue'
Get-Printer -ErrorAction SilentlyContinue | ForEach-Object {
    Get-PrintJob -PrinterName $_.Name -ErrorAction SilentlyContinue | Remove-PrintJob -ErrorAction SilentlyContinue
}
Stop-Service -Name Spooler -Force -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 400
$spoolDir = Join-Path $env:SystemRoot 'System32\spool\PRINTERS'
if (Test-Path -LiteralPath $spoolDir) {
    Get-ChildItem -LiteralPath $spoolDir -File -Force -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue
}
Start-Service -Name Spooler -ErrorAction Stop
`
	out, err := runPowerShell(psScript)
	if err != nil {
		return fmt.Errorf("인쇄 스풀러 초기화 실패: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

// ExecuteAdminActionFile executes a serialized AdminActionPayload in an elevated child process.
func ExecuteAdminActionFile(actionFile string) error {
	raw, err := os.ReadFile(actionFile)
	if err != nil {
		return err
	}
	var payload AdminActionPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	var execErr error
	switch payload.Action {
	case "install_printer":
		execErr = installVirtualPrinterAdmin(payload.InstallReq)
	case "uninstall_printer":
		execErr = uninstallVirtualPrinterAdmin(payload.PrinterName)
	case "fix_snmp":
		execErr = disablePortSNMPAdmin(payload.PortName)
	case "install_driver":
		execErr = installDriverAdmin(payload.DriverName, payload.InfPath)
	case "reset_spooler":
		execErr = resetPrintSpoolerAdmin()
	default:
		execErr = fmt.Errorf("알 수 없는 관리자 작업: %s", payload.Action)
	}
	if execErr != nil {
		_ = os.WriteFile(actionFile+".err", []byte(execErr.Error()), 0o600)
		return execErr
	}
	return nil
}

// PrintWindowsTestPage triggers a genuine Windows Spooler test page through the installed real printer driver.
func PrintWindowsTestPage(printerName string) error {
	printerName = strings.TrimSpace(printerName)
	if printerName == "" {
		return errors.New("프린터 이름이 비어 있습니다")
	}
	psScript := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
$target = %s
$prn = Get-CimInstance -ClassName Win32_Printer | Where-Object { $_.Name -eq $target } | Select-Object -First 1
if (-not $prn) {
    throw "프린터를 찾을 수 없습니다: $target"
}
$res = Invoke-CimMethod -InputObject $prn -MethodName PrintTestPage
if ($res.ReturnValue -ne 0) {
    throw "Windows 시험 인쇄 호출 오류 코드: $($res.ReturnValue)"
}
`, psQuote(printerName))
	out, err := runPowerShell(psScript)
	if err != nil {
		return fmt.Errorf("Windows 드라이버 시험 인쇄 실패: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

// OpenPath opens a file, folder, or URL using Win32 ShellExecuteW.
func OpenPath(target string) error {
	return shellOpen("open", target, "")
}

// OpenWebDashboard opens the management UI in compact Edge/Chrome --app mode if available, falling back to the default browser.
func OpenWebDashboard(url string) error {
	candidates := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	}
	for _, browser := range candidates {
		if st, err := os.Stat(browser); err == nil && !st.IsDir() {
			cmd := exec.Command(browser, "--app="+url, "--window-size=1360,860")
			if cmd.Start() == nil {
				return nil
			}
		}
	}
	return OpenPath(url)
}

// RevealInExplorer opens File Explorer with the given file highlighted.
func RevealInExplorer(filePath string) error {
	cmd := exec.Command("explorer.exe", "/select,"+filepath.Clean(filePath))
	return cmd.Start()
}

func pickRecommendedDriver(details []DriverInfo) string {
	for _, d := range details {
		if d.DriverType == "PS" && d.Recommended {
			return d.Name
		}
	}
	for _, d := range details {
		if d.DriverType == "PCL" && d.Recommended {
			return d.Name
		}
	}
	return ""
}

// SanitizePortToken strips non-alphanumeric characters for port names.
func SanitizePortToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "lp"
	}
	return b.String()
}

func psQuote(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	// Escape ASCII and Unicode smart single quotes treated as string delimiters by PowerShell 5.1.
	replacer := strings.NewReplacer(
		"'", "''",
		"\u2018", "\u2018\u2018",
		"\u2019", "\u2019\u2019",
		"\u201A", "\u201A\u201A",
		"\u201B", "\u201B\u201B",
	)
	return "'" + replacer.Replace(s) + "'"
}

func runPowerShell(script string) (string, error) {
	// Ensure UTF-8 output from PowerShell so Korean printer/driver names never garble.
	wrapped := "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8\n" + script
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", wrapped)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if stderr.Len() > 0 {
			return stderr.String(), err
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}
