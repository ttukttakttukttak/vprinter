package lpdserver

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vprinter/internal/config"
	"vprinter/internal/converter"
	"vprinter/internal/logger"
	"vprinter/internal/tcpserver"
)

func TestLPDRFC1179ToJPG(t *testing.T) {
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
	cfg.ActiveProfile = "jpg-high"
	for i := range cfg.Profiles {
		cfg.Profiles[i].SaveMode = "auto"
		cfg.Profiles[i].PlaySound = false
		cfg.Profiles[i].SaveDir = saveDir
		cfg.Profiles[i].DPI = 120
	}
	if err := cfgMgr.Update(cfg); err != nil {
		t.Fatal(err)
	}

	combiner, err := converter.NewCombineQueue(filepath.Join(tmp, "q"))
	if err != nil {
		t.Fatal(err)
	}
	log := logger.New(50)
	tcpSrv := tcpserver.New(cfgMgr, log, combiner)
	lpdSrv := New(tcpSrv, log)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lpdSrv.Sync(ctx, true, "127.0.0.1:0")
	defer lpdSrv.Stop()

	st := lpdSrv.Status()
	if !st.Listening {
		t.Fatalf("LPD server not listening: %+v", st)
	}

	conn, err := net.DialTimeout("tcp", st.ListenAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	readAck := func(step string) {
		var ack [1]byte
		if _, err := conn.Read(ack[:]); err != nil || ack[0] != 0x00 {
			t.Fatalf("%s expected 0x00 ACK, got %v (err=%v)", step, ack, err)
		}
	}

	// 1. Receive job in queue 'lp'
	_, _ = conn.Write([]byte("\x02lp\n"))
	readAck("select queue")

	// 2. Send control file
	ctrl := []byte("Hlocalhost\nPuser\nJ증명서_LPR출력테스트\n")
	_, _ = fmt.Fprintf(conn, "\x02%d cfA001localhost\n", len(ctrl))
	readAck("ctrl header")
	_, _ = conn.Write(append(ctrl, 0x00))
	readAck("ctrl body")

	// 3. Send PostScript data file
	data := converter.BuildTestPostScript("Untitled")
	_, _ = fmt.Fprintf(conn, "\x03%d dfA001localhost\n", len(data))
	readAck("data header")
	_, _ = conn.Write(append(data, 0x00))
	readAck("data body")
	_ = conn.Close()

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		hist := cfgMgr.ListHistory()
		if len(hist) >= 1 && hist[0].Status == "ok" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	hist := cfgMgr.ListHistory()
	if len(hist) != 1 || hist[0].Format != "jpg" || len(hist[0].OutputFiles) != 1 {
		t.Fatalf("expected 1 JPG history item from LPD, got %+v", hist)
	}
	if !strings.Contains(hist[0].JobName, "증명서_LPR출력테스트") {
		t.Fatalf("expected Korean job name from LPD control file, got %q", hist[0].JobName)
	}
	jpgBytes, err := os.ReadFile(hist[0].OutputFiles[0])
	if err != nil || !bytes.HasPrefix(jpgBytes, []byte{0xFF, 0xD8, 0xFF}) {
		t.Fatalf("expected valid JPEG magic header, err=%v", err)
	}
}
