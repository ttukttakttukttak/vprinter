package tcpserver

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vprinter/internal/config"
	"vprinter/internal/converter"
	"vprinter/internal/logger"
)

func TestEndToEndTCPPrintAndCombine(t *testing.T) {
	tools := converter.DetectTools("", "")
	if !tools.GhostscriptOK {
		t.Skip("Ghostscript not installed")
	}

	tmp := t.TempDir()
	saveDir := filepath.Join(tmp, "out")
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgMgr.Get()
	cfg.GhostscriptExe = tools.GhostscriptPath
	cfg.GhostPCLExe = tools.GhostPCLPath
	for i := range cfg.Profiles {
		cfg.Profiles[i].SaveMode = "auto"
		cfg.Profiles[i].PlaySound = false
		cfg.Profiles[i].SaveDir = saveDir
		cfg.Profiles[i].FileTemplate = "{DOC}"
	}
	if err := cfgMgr.Update(cfg); err != nil {
		t.Fatal(err)
	}

	combiner, err := converter.NewCombineQueue(filepath.Join(tmp, "queue"))
	if err != nil {
		t.Fatal(err)
	}
	log := logger.New(100)
	srv := New(cfgMgr, log, combiner)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := srv.Start(ctx, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	addr := srv.Stats().ListenAddr

	// 1. Direct TCP 9100 single print job
	sendJob := func(name string) {
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		if _, err := conn.Write(converter.BuildTestPostScript(name)); err != nil {
			t.Fatalf("write: %v", err)
		}
		_ = conn.Close()
	}

	sendJob("Invoice_01")

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		hist := cfgMgr.ListHistory()
		if len(hist) >= 1 && hist[0].Status == "ok" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	hist := cfgMgr.ListHistory()
	if len(hist) != 1 || hist[0].Status != "ok" || len(hist[0].OutputFiles) != 1 {
		t.Fatalf("unexpected history after single job: %+v", hist)
	}
	pdfBytes, err := os.ReadFile(hist[0].OutputFiles[0])
	if err != nil || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("invalid PDF output at %s: %v", hist[0].OutputFiles[0], err)
	}

	// 1b. Re-export the completed PDF job to JPG without re-printing
	reItem, err := srv.ReExportHistoryJob(ctx, hist[0].ID, config.FormatJPG, "color", "separate", 150, 90)
	if err != nil || len(reItem.OutputFiles) != 1 || !strings.HasSuffix(reItem.OutputFiles[0], ".jpg") {
		t.Fatalf("ReExportHistoryJob to JPG failed: item=%+v, err=%v", reItem, err)
	}

	// 2. Combine Mode: send 2 jobs over TCP, then merge
	if err := cfgMgr.SetCombineMode(true); err != nil {
		t.Fatal(err)
	}
	sendJob("Part_A")
	sendJob("Part_B")

	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(combiner.List()) == 2 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if len(combiner.List()) != 2 {
		t.Fatalf("expected 2 queued combine jobs, got %d", len(combiner.List()))
	}

	merged, err := srv.FlushCombineQueue(ctx, "Combined_AB")
	if err != nil {
		t.Fatalf("FlushCombineQueue failed: %v", err)
	}
	if len(merged.OutputFiles) != 1 {
		t.Fatalf("expected 1 merged PDF, got %+v", merged)
	}
	mb, err := os.ReadFile(merged.OutputFiles[0])
	if err != nil || !bytes.HasPrefix(mb, []byte("%PDF-")) {
		t.Fatalf("merged file is not valid PDF: %v", err)
	}
}
