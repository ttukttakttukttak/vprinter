//go:build windows

package winprinter

import (
	"strings"
	"testing"
	"unsafe"
)

func TestShellExecuteStructSize(t *testing.T) {
	// On 64-bit Windows, SHELLEXECUTEINFOW MUST be exactly 112 bytes; OPENFILENAMEW MUST be 152 bytes.
	if got := unsafe.Sizeof(shellExecuteInfoW{}); got != 112 {
		t.Fatalf("expected SHELLEXECUTEINFOW size 112 on amd64, got %d", got)
	}
	if got := unsafe.Sizeof(openFileNameW{}); got != 152 {
		t.Fatalf("expected OPENFILENAMEW size 152 on amd64, got %d", got)
	}
}

func TestClassifyDriverAndDedicatedIP(t *testing.T) {
	cases := []struct {
		name, data, cfg string
		wantType        string
		wantRec         bool
	}{
		{"Samsung Universal Print Driver 3 PS", `C:\spool\up00a.ppd`, `C:\spool\PS5UI.DLL`, "PS", true},
		{"MS Publisher Color Printer", `C:\spool\MSCOL11.PPD`, `C:\spool\PS5UI.DLL`, "PS", true},
		{"HP Color LaserJet 8550 PCL", `C:\spool\HPC6LI5L.GPD`, `C:\spool\UNIDRVUI.DLL`, "PCL", true},
		{"Microsoft Print To PDF", `MPDW-PDC.xml`, `PrintConfig.dll`, "OTHER", false},
		{"Brother DCP-T730DW Printer", `BRSPT730DW23C.DSI`, `BRUII23C.DLL`, "OTHER", false},
	}
	for _, tc := range cases {
		gotType, gotRec := ClassifyDriver(tc.name, tc.data, tc.cfg)
		if gotType != tc.wantType || gotRec != tc.wantRec {
			t.Fatalf("ClassifyDriver(%q) = (%s, %v), want (%s, %v)", tc.name, gotType, gotRec, tc.wantType, tc.wantRec)
		}
	}

	ip := GenerateDedicatedLoopbackIP([]PortInfo{{HostAddress: "127.0.0.1"}})
	if len(ip) < 8 || ip[:7] != "127.24." {
		t.Fatalf("unexpected generated loopback IP: %s", ip)
	}
}

func TestBuildInstallPrinterScriptSetsColorTrue(t *testing.T) {
	script := buildInstallPrinterScript("VPrinter_127_0_0_1_9100", "127.0.0.1", 9100, "VPrinter Color", "MS Publisher Color Printer", "")
	for _, want := range []string{
		"try {",
		"Set-PrintConfiguration -PrinterName $printerName -Color $true -ErrorAction Stop",
		"} catch {",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected install script to contain %q, got:\n%s", want, script)
		}
	}
}
