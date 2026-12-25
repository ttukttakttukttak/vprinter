package config

import (
	"path/filepath"
	"testing"
)

func TestValidateToolPath(t *testing.T) {
	allowedGS := []string{
		"",
		`C:\Program Files\gs\gs10.06.0\bin\gswin64c.exe`,
		`C:\Program Files (x86)\gs\gs10.06.0\bin\gswin32c.exe`,
		"/usr/bin/gs",
		"gswin64c.exe",
	}
	for _, p := range allowedGS {
		if err := ValidateToolPath(p, "ghostscript"); err != nil {
			t.Errorf("ValidateToolPath(%q, ghostscript) unexpected error: %v", p, err)
		}
	}

	allowedGPCL := []string{
		"",
		`C:\Program Files\gs\gs10.06.0\bin\gpcl6win64.exe`,
		`C:\Program Files\GhostPDL\gpcl6win32.exe`,
		"/usr/local/bin/gpcl6",
		"pcl6.exe",
	}
	for _, p := range allowedGPCL {
		if err := ValidateToolPath(p, "ghostpcl"); err != nil {
			t.Errorf("ValidateToolPath(%q, ghostpcl) unexpected error: %v", p, err)
		}
	}

	rejected := []struct {
		path string
		kind string
	}{
		{`C:\Windows\System32\cmd.exe`, "ghostscript"},
		{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, "ghostscript"},
		{"/bin/sh", "ghostscript"},
		{`C:\Windows\System32\cmd.exe`, "ghostpcl"},
		{"/usr/bin/python3", "ghostpcl"},
		{"gswin64c.exe\nmalicious", "ghostscript"},
	}
	for _, tc := range rejected {
		if err := ValidateToolPath(tc.path, tc.kind); err == nil {
			t.Errorf("ValidateToolPath(%q, %q) expected error, got nil", tc.path, tc.kind)
		}
	}

	// Ensure Manager.Update rejects malicious tool path.
	mgr, err := NewManager(filepath.Join(t.TempDir(), "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := mgr.Get()
	cfg.GhostscriptExe = `C:\Windows\System32\cmd.exe`
	if err := mgr.Update(cfg); err == nil {
		t.Fatal("expected Manager.Update to reject cmd.exe as GhostscriptExe")
	}
}

func TestSanitizeFilenameAndApplyRules(t *testing.T) {
	if got := SanitizeFilename(`report:2026/01*<draft>?.pdf`); got != "report_2026_01_draft_.pdf" {
		t.Fatalf("unexpected SanitizeFilename result: %q", got)
	}
	if got := SanitizeFilename("   ...   "); got != "document" {
		t.Fatalf("expected fallback 'document', got %q", got)
	}

	rules := []ReplaceRule{
		{Pattern: "Microsoft Word - ", Replacement: "", UseRegex: false},
		{Pattern: `\s+`, Replacement: "_", UseRegex: true},
	}
	if got := ApplyDocNameRules("Microsoft Word - 2026 보고서", rules); got != "2026_보고서" {
		t.Fatalf("unexpected ApplyDocNameRules result: %q", got)
	}
}
