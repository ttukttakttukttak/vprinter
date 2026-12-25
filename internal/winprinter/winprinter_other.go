//go:build !windows

package winprinter

import (
	"context"
	"errors"
	"runtime"
)

var ErrAlreadyRunning = errors.New("이미 VPrinter가 실행 중입니다")

func AcquireSingleInstance(name string) (func(), error) {
	return func() {}, nil
}

func ShowMessageBox(title, message string, isError bool) {}

func EnableHighDPI() {}

func ClassifyDriver(name, dataFile, configFile string) (string, bool) {
	return "OTHER", false
}

func DefaultInboxDrivers() []InboxDriverOption {
	return nil
}

func ListLocalIPv4s() []string {
	return []string{"127.0.0.1"}
}

func GenerateDedicatedLoopbackIP(existingPorts []PortInfo) string {
	return "127.24.10.10"
}

func GetSystemInfo() SystemInfo {
	return SystemInfo{
		OS:            runtime.GOOS + "/" + runtime.GOARCH,
		SpoolerStatus: "N/A (non-Windows)",
		LocalIPs:      []string{"127.0.0.1"},
	}
}

func FindPrinterByHostIP(hostIP string) string {
	return ""
}

func InstallVirtualPrinter(req InstallRequest) error {
	return errors.New("Windows 프린터 자동 설치는 Windows 환경에서만 지원됩니다")
}

func InstallDriver(driverName, infPath string) error {
	return errors.New("Windows 드라이버 설치는 Windows 환경에서만 지원됩니다")
}

func UninstallVirtualPrinter(printerName string) error {
	return errors.New("Windows 프린터 제거는 Windows 환경에서만 지원됩니다")
}

func DisablePortSNMP(portName string) error {
	return errors.New("Windows 포트 설정은 Windows 환경에서만 지원됩니다")
}

func ResetPrintSpooler() error {
	return errors.New("Windows 스풀러 초기화는 Windows 환경에서만 지원됩니다")
}

func ExecuteAdminActionFile(actionFile string) error {
	return errors.New("not supported on this OS")
}

func PrintWindowsTestPage(printerName string) error {
	return errors.New("Windows 시험 인쇄는 Windows 환경에서만 지원됩니다")
}

func OpenPath(target string) error {
	return errors.New("not supported on this OS")
}

func OpenWebDashboard(url string) error {
	return errors.New("not supported on this OS")
}

func RevealInExplorer(filePath string) error {
	return errors.New("not supported on this OS")
}

func ShowSaveAsDialog(title, initialDir, defaultFileName, ext string) (string, bool) {
	return "", false
}

func ShowBrowseFolderDialog(title string) (string, bool) {
	return "", false
}

func ShowOpenINFDialog(title string) (string, bool) {
	return "", false
}

func IsCurrentProcessAdmin() bool {
	return false
}

func PlayDingDong() {}

func DecodeCP949(b []byte) string {
	return string(b)
}

func ActiveSpoolerDocumentName() string {
	return ""
}

func ActiveSpoolerJobInfo() (string, string) {
	return "", ""
}

func StartSpoolerWatcher(ctx context.Context) {}

func RecentSpoolerDocumentName() string {
	return ""
}

func RecentSpoolerJobInfo() (string, string) {
	return "", ""
}
