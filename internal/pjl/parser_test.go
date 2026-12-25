package pjl

import (
	"bytes"
	"runtime"
	"testing"
)

func TestParsePostScriptWithPJL(t *testing.T) {
	raw := []byte("\x1b%-12345X@PJL JOB NAME=\"Report_2026.docx\"\r\n" +
		"@PJL SET USERNAME=\"hong\"\r\n" +
		"@PJL ENTER LANGUAGE=POSTSCRIPT\r\n" +
		"%!PS-Adobe-3.0\n" +
		"/Helvetica findfont 12 scalefont setfont\n" +
		"showpage\n" +
		"%%EOF\n" +
		"\x1b%-12345X@PJL EOJ\r\n\x1b%-12345X")

	meta := Parse(raw)
	if meta.JobName != "Report_2026.docx" {
		t.Fatalf("expected JobName Report_2026.docx, got %q", meta.JobName)
	}
	if meta.UserName != "hong" {
		t.Fatalf("expected UserName hong, got %q", meta.UserName)
	}
	if meta.Language != LangPostScript {
		t.Fatalf("expected LangPostScript, got %s", meta.Language)
	}
	payload := ExtractPayload(raw, meta)
	if !bytes.HasPrefix(payload, []byte("%!PS-Adobe-3.0")) {
		t.Fatalf("unexpected payload prefix: %q", string(payload[:min(30, len(payload))]))
	}
	if bytes.Contains(payload, []byte("@PJL EOJ")) {
		t.Fatalf("trailing PJL EOJ was not stripped")
	}
}

func TestParsePCLXL(t *testing.T) {
	raw := []byte("\x1b%-12345X@PJL JOB NAME=\"Invoice\"\r\n" +
		"@PJL ENTER LANGUAGE=PCLXL\r\n" +
		") HP-PCL XL;2;0;Comment\n\x00\x01\x02")

	meta := Parse(raw)
	if meta.JobName != "Invoice" {
		t.Fatalf("expected JobName Invoice, got %q", meta.JobName)
	}
	if meta.Language != LangPCLXL {
		t.Fatalf("expected LangPCLXL, got %s", meta.Language)
	}
}

func TestParseRawPDF(t *testing.T) {
	raw := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	meta := Parse(raw)
	if meta.Language != LangPDF {
		t.Fatalf("expected LangPDF, got %s", meta.Language)
	}
}

func TestParsePCL5WithoutPJL(t *testing.T) {
	raw := []byte("\x1bE\x1b&l0OHello PCL5\x0c\x1bE")
	meta := Parse(raw)
	if meta.Language != LangPCL5 {
		t.Fatalf("expected LangPCL5, got %s", meta.Language)
	}
}

func TestIsMangledJobName(t *testing.T) {
	if !IsWeakJobName("~~~~~~ 2025~~ ~~,~~~~~,~~~~~~~~.pdf") {
		t.Fatal("expected mangled tilde job name to be detected")
	}
	if !IsWeakJobName("Untitled") || !IsWeakJobName("Local Downlevel Document") {
		t.Fatal("expected generic placeholder job name to be detected as weak")
	}
	if IsWeakJobName("샘플문서_2026_보고서_한글제목.pdf") {
		t.Fatal("did not expect valid Korean job name to be marked weak")
	}
}

func TestExtractPostScriptTitleFallback(t *testing.T) {
	raw := []byte("\x1b%-12345X@PJL JOB NAME=\"Untitled\"\r\n" +
		"@PJL ENTER LANGUAGE=POSTSCRIPT\r\n" +
		"%!PS-Adobe-3.0\n" +
		"%%Title: (샘플문서_2026_보고서.pdf)\n" +
		"showpage\n%%EOF\n")
	meta := Parse(raw)
	if meta.JobName != "샘플문서_2026_보고서.pdf" {
		t.Fatalf("expected PostScript title fallback, got %q", meta.JobName)
	}
}

func TestExtractPostScriptHexCP949Title(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("CP949 decoding requires Windows Win32 MultiByteToWideChar")
	}
	raw := []byte("\x1b%-12345X@PJL JOB NAME=\"Untitled\"\r\n" +
		"@PJL ENTER LANGUAGE=POSTSCRIPT\r\n" +
		"%!PS-Adobe-3.0\n" +
		"%%Title: <BBF9C7C3B9AEBCAD5F323032365FBAB8B0EDBCAD5FC7D1B1DBC1A6B8F12E706466>\n" +
		"showpage\n%%EOF\n")
	meta := Parse(raw)
	want := "샘플문서_2026_보고서_한글제목.pdf"
	if meta.JobName != want {
		t.Fatalf("expected %q, got %q", want, meta.JobName)
	}
}
