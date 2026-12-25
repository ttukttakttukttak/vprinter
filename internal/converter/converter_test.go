package converter

import (
	"bytes"
	"context"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"vprinter/internal/config"
	"vprinter/internal/pjl"
)

func TestPostScriptConversionAndFormats(t *testing.T) {
	eng := New("", "")
	if eng.GSPath == "" {
		t.Skip("Ghostscript not installed on host")
	}

	tmp := t.TempDir()
	psRaw := BuildTestPostScript("UnitTestDoc")
	meta := pjl.Parse(psRaw)
	payload := pjl.ExtractPayload(psRaw, meta)

	psPath := filepath.Join(tmp, "test.ps")
	if err := os.WriteFile(psPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	pdfPath := filepath.Join(tmp, "out.pdf")
	if err := eng.StreamToPDF(context.Background(), pjl.LangPostScript, psPath, pdfPath, 150); err != nil {
		t.Fatalf("StreamToPDF failed: %v", err)
	}
	pdfBytes, err := os.ReadFile(pdfPath)
	if err != nil || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("expected valid PDF output, err=%v", err)
	}
	if gotPages := CountPDFPages(pdfPath); gotPages != 1 {
		t.Fatalf("expected 1 page, got %d", gotPages)
	}

	// Live preview JPEG render test
	prevBytes, err := eng.RenderPreviewJPEG(context.Background(), pdfPath, 1, 120)
	if err != nil || len(prevBytes) < 100 {
		t.Fatalf("RenderPreviewJPEG failed: %v", err)
	}

	// Test Image-only PDF export
	profImgPDF := config.Profile{
		OutputFormat: config.FormatPDFImage,
		ColorMode:    "gray",
		DPI:          100,
		JPEGQuality:  90,
		PageRotate:   90,
		PDFPassword:  "secret123",
	}
	files, err := eng.FinalizeOutput(context.Background(), pdfPath, profImgPDF, tmp, "img_doc")
	if err != nil {
		t.Fatalf("FinalizeOutput(pdf_image+rotate+encrypt) failed: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 image PDF, got %d", len(files))
	}
	b, err := os.ReadFile(files[0])
	if err != nil || !bytes.HasPrefix(b, []byte("%PDF-")) || !bytes.Contains(b, []byte("/Encrypt")) {
		t.Fatalf("expected encrypted image PDF, err=%v", err)
	}

	// Test PDF + JPG simultaneous export
	profBoth := config.Profile{
		OutputFormat: config.FormatPDFAndJPG,
		ColorMode:    "color",
		DPI:          150,
		JPEGQuality:  92,
	}
	bothFiles, err := eng.FinalizeOutput(context.Background(), pdfPath, profBoth, tmp, "both_doc")
	if err != nil || len(bothFiles) != 2 {
		t.Fatalf("expected 2 outputs (PDF + JPG), got %v, err=%v", bothFiles, err)
	}

	// Test PNG export
	profPNG := config.Profile{
		OutputFormat: config.FormatPNG,
		DPI:          100,
	}
	pngs, err := eng.FinalizeOutput(context.Background(), pdfPath, profPNG, tmp, "png_doc")
	if err != nil || len(pngs) != 1 {
		t.Fatalf("FinalizeOutput(png) failed: %v", err)
	}
	pb, err := os.ReadFile(pngs[0])
	if err != nil || !bytes.HasPrefix(pb, []byte("\x89PNG")) {
		t.Fatalf("expected PNG header, err=%v", err)
	}

	// Test 1200 DPI ultra-high resolution JPG export
	jpg1200, err := eng.FinalizeOutput(context.Background(), pdfPath, config.Profile{
		OutputFormat: config.FormatJPG,
		ColorMode:    "color",
		DPI:          1200,
		JPEGQuality:  92,
	}, tmp, "ultra_1200dpi")
	if err != nil || len(jpg1200) != 1 {
		t.Fatalf("FinalizeOutput(1200 DPI JPG) failed: %v", err)
	}
	b1200, err := os.ReadFile(jpg1200[0])
	if err != nil {
		t.Fatal(err)
	}
	cfg1200, err := jpeg.DecodeConfig(bytes.NewReader(b1200))
	if err != nil || cfg1200.Width < 9000 || cfg1200.Height < 12000 {
		t.Fatalf("expected ~9920x14030 px at 1200 DPI, got %+v, err=%v", cfg1200, err)
	}
}

func TestMultiPageVerticalStitchAndZip(t *testing.T) {
	eng := New("", "")
	if eng.GSPath == "" {
		t.Skip("Ghostscript not installed on host")
	}

	tmp := t.TempDir()
	twoPagePS := []byte("%!PS-Adobe-3.0\n%%Pages: 2\n%%Page: 1 1\n" +
		"/Helvetica-Bold findfont 24 scalefont setfont 72 700 moveto (Page One) show showpage\n" +
		"%%Page: 2 2\n" +
		"/Helvetica-Bold findfont 24 scalefont setfont 72 700 moveto (Page Two) show showpage\n%%EOF\n")
	psPath := filepath.Join(tmp, "two.ps")
	if err := os.WriteFile(psPath, twoPagePS, 0o644); err != nil {
		t.Fatal(err)
	}
	pdfPath := filepath.Join(tmp, "two.pdf")
	if err := eng.StreamToPDF(context.Background(), pjl.LangPostScript, psPath, pdfPath, 120); err != nil {
		t.Fatal(err)
	}
	if pages := CountPDFPages(pdfPath); pages != 2 {
		t.Fatalf("expected 2 pages, got %d", pages)
	}

	// Vertical stitched single JPG
	stitched, err := eng.FinalizeOutput(context.Background(), pdfPath, config.Profile{
		OutputFormat:  config.FormatJPG,
		ColorMode:     "color",
		DPI:           100,
		JPEGQuality:   90,
		ImagePageMode: "merge_vertical",
	}, tmp, "stitched_doc")
	if err != nil || len(stitched) != 1 {
		t.Fatalf("expected 1 stitched JPG, got %v, err=%v", stitched, err)
	}
	rawJPG, err := os.ReadFile(stitched[0])
	if err != nil {
		t.Fatal(err)
	}
	jCfg, err := jpeg.DecodeConfig(bytes.NewReader(rawJPG))
	if err != nil || jCfg.Height < 1800 {
		t.Fatalf("expected tall stitched JPEG (>1800px height), got %+v, err=%v", jCfg, err)
	}

	// Multi-page ZIP bundle
	zipped, err := eng.FinalizeOutput(context.Background(), pdfPath, config.Profile{
		OutputFormat:  config.FormatJPG,
		DPI:           100,
		ImagePageMode: "zip",
	}, tmp, "zip_doc")
	if err != nil || len(zipped) != 1 || filepath.Ext(zipped[0]) != ".zip" {
		t.Fatalf("expected 1 .zip output, got %v, err=%v", zipped, err)
	}
}

func TestPCL5Conversion(t *testing.T) {
	eng := New("", "")
	if eng.GPCLPath == "" {
		t.Skip("GhostPCL not installed on host")
	}

	tmp := t.TempDir()
	pcl := []byte("\x1b%-12345X@PJL JOB NAME=\"PCLTest\"\r\n@PJL ENTER LANGUAGE=PCL\r\n\x1bEHello from PCL5 Virtual Printer!\r\n\x0c\x1bE\x1b%-12345X")
	inPath := filepath.Join(tmp, "test.pcl")
	if err := os.WriteFile(inPath, pcl, 0o644); err != nil {
		t.Fatal(err)
	}

	outPDF := filepath.Join(tmp, "pcl.pdf")
	if err := eng.StreamToPDF(context.Background(), pjl.LangPCL5, inPath, outPDF, 150); err != nil {
		t.Fatalf("PCL5 StreamToPDF failed: %v", err)
	}
	b, err := os.ReadFile(outPDF)
	if err != nil || !bytes.HasPrefix(b, []byte("%PDF-")) {
		t.Fatalf("expected valid PDF from PCL5, err=%v", err)
	}
}

func TestStripTitleAndAuthorMetadata(t *testing.T) {
	eng := New("", "")
	if eng.GSPath == "" {
		t.Skip("Ghostscript not installed on host")
	}

	tmp := t.TempDir()
	ps := []byte("%!PS-Adobe-3.0\n" +
		"%%Title: SecretTitleShouldBeRemoved\n" +
		"%%For: SecretAuthorUser\n" +
		"[ /Title (DocInfoTitle) /Author (DocInfoAuthor) /DOCINFO pdfmark\n" +
		"/Helvetica findfont 12 scalefont setfont\n" +
		"72 720 moveto (Metadata Test) show\n" +
		"showpage\n%%EOF\n")
	psPath := filepath.Join(tmp, "meta.ps")
	if err := os.WriteFile(psPath, ps, 0o644); err != nil {
		t.Fatal(err)
	}

	outPDF := filepath.Join(tmp, "clean.pdf")
	if err := eng.StreamToPDFWithOptions(context.Background(), pjl.LangPostScript, psPath, outPDF, 150, true); err != nil {
		t.Fatalf("StreamToPDFWithOptions failed: %v", err)
	}
	pdfBytes, err := os.ReadFile(outPDF)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"SecretTitleShouldBeRemoved", "SecretAuthorUser", "DocInfoTitle", "DocInfoAuthor"} {
		if bytes.Contains(pdfBytes, []byte(forbidden)) {
			t.Fatalf("expected %q to be stripped from PDF metadata, but it was still present", forbidden)
		}
	}
}
