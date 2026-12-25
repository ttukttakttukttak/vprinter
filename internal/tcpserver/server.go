package tcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vprinter/internal/config"
	"vprinter/internal/converter"
	"vprinter/internal/logger"
	"vprinter/internal/pjl"
	"vprinter/internal/winprinter"
)

// Stats reports live server counters.
type Stats struct {
	Listening  bool   `json:"listening"`
	ListenAddr string `json:"listen_addr"`
	ActiveRecv int64  `json:"active_recv"`
	ActiveConv int64  `json:"active_conv"`
	TotalJobs  int64  `json:"total_jobs"`
	FailedJobs int64  `json:"failed_jobs"`
}

// JobContext carries metadata about how a print job arrived.
type JobContext struct {
	FallbackName string
	PrinterName  string
	LocalIP      string
	RemoteAddr   string
	Protocol     string // "RAW:9100", "LPD:515", "MANUAL"
}

// Server listens on TCP 9100 (Raw / JetDirect) and coordinates conversion for all print protocols.
type Server struct {
	cfgMgr   *config.Manager
	log      *logger.Logger
	combiner *converter.CombineQueue

	mu           sync.Mutex
	saveDialogMu sync.Mutex
	listener     net.Listener
	listenAddr   string
	running      bool
	notifyHook   func(title, msg string)

	activeRecv atomic.Int64
	activeConv atomic.Int64
	totalJobs  atomic.Int64
	failedJobs atomic.Int64
}

// New creates a new Raw TCP print server.
func New(cfgMgr *config.Manager, log *logger.Logger, combiner *converter.CombineQueue) *Server {
	return &Server{
		cfgMgr:   cfgMgr,
		log:      log,
		combiner: combiner,
	}
}

// SetNotifyHook registers an optional desktop/tray notification callback invoked when jobs complete.
func (s *Server) SetNotifyHook(fn func(title, msg string)) {
	s.mu.Lock()
	s.notifyHook = fn
	s.mu.Unlock()
}

func (s *Server) emitNotify(title, msg string) {
	if !s.cfgMgr.Get().TrayBalloon {
		return
	}
	s.mu.Lock()
	fn := s.notifyHook
	s.mu.Unlock()
	if fn != nil {
		fn(title, msg)
	}
}

// Start begins listening on addr (retrying briefly if a previous instance is still releasing the socket)
// and accepts print connections until ctx is canceled.
func (s *Server) Start(ctx context.Context, addr string) error {
	var ln net.Listener
	var err error
	for attempt := 0; attempt < 12; attempt++ {
		ln, err = listenTCP4Preferred(addr)
		if err == nil {
			break
		}
		if attempt < 11 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	s.mu.Lock()
	s.listener = ln
	s.listenAddr = ln.Addr().String()
	s.running = true
	s.mu.Unlock()

	s.log.Info("TCP", "IP 프린터 Raw 수신 서버 시작: %s", s.listenAddr)

	go func() {
		<-ctx.Done()
		s.Stop()
	}()

	go s.acceptLoop(ctx, ln)
	return nil
}

func listenTCP4Preferred(addr string) (net.Listener, error) {
	// Prefer IPv4 socket when binding 0.0.0.0 or IPv4 literal so 127.x.x.x loopback block binds cleanly on Windows.
	host, _, err := net.SplitHostPort(addr)
	if err == nil && (host == "0.0.0.0" || strings.Count(host, ".") == 3) {
		if ln, err4 := net.Listen("tcp4", addr); err4 == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", addr)
}

// Restart hot-reloads the TCP listener onto a new bind address if changed.
func (s *Server) Restart(ctx context.Context, addr string) error {
	s.mu.Lock()
	cur := s.listenAddr
	running := s.running
	s.mu.Unlock()
	if running && cur == addr {
		return nil
	}
	s.Stop()
	return s.Start(ctx, addr)
}

// Stop closes the active TCP listener.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
	s.running = false
}

// Stats returns a snapshot of live server metrics.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	running := s.running
	addr := s.listenAddr
	s.mu.Unlock()
	return Stats{
		Listening:  running,
		ListenAddr: addr,
		ActiveRecv: s.activeRecv.Load(),
		ActiveConv: s.activeConv.Load(),
		TotalJobs:  s.totalJobs.Load(),
		FailedJobs: s.failedJobs.Load(),
	}
}

// DialLoopbackAddr returns a dialable local IPv4 address for the active TCP listener
// (translating wildcard 0.0.0.0 / :: to 127.0.0.1).
func (s *Server) DialLoopbackAddr() string {
	st := s.Stats()
	if st.ListenAddr == "" {
		return "127.0.0.1:9100"
	}
	host, port, err := net.SplitHostPort(st.ListenAddr)
	if err != nil {
		return st.ListenAddr
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

const maxConcurrentConns = 16

func (s *Server) acceptLoop(ctx context.Context, ln net.Listener) {
	sem := make(chan struct{}, maxConcurrentConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				s.log.Info("TCP", "IP 프린터 Raw 서버 리스너 종료 (%s)", ln.Addr().String())
				return
			}
			s.log.Warn("TCP", "연결 수락 오류: %v", err)
			continue
		}
		select {
		case sem <- struct{}{}:
			go func(c net.Conn) {
				defer func() { <-sem }()
				s.handleConn(ctx, c)
			}(conn)
		default:
			s.log.Warn("TCP", "동시 연결 한도(%d) 초과로 연결 거부 (%s)", maxConcurrentConns, conn.RemoteAddr())
			_ = conn.Close()
		}
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	connClosed := false
	closeConnNow := func() {
		if !connClosed {
			connClosed = true
			_ = conn.Close()
		}
	}
	defer closeConnNow()

	s.activeRecv.Add(1)
	defer s.activeRecv.Add(-1)

	remote := conn.RemoteAddr().String()
	localIP, _, _ := net.SplitHostPort(conn.LocalAddr().String())

	// Capture Unicode document name and printer name from Windows Print Spooler.
	spoolDoc, spoolPrn := winprinter.RecentSpoolerJobInfo()
	if spoolPrn == "" && localIP != "" {
		spoolPrn = winprinter.FindPrinterByHostIP(localIP)
	}
	if spoolDoc != "" {
		s.log.Info("SPOOL", "스풀러 원본 작업 감지: 문서=%q 프린터=%q", spoolDoc, spoolPrn)
	}
	s.log.Info("TCP", "인쇄 스트림 수신 시작 (수신IP=%s ← %s)", localIP, remote)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))

	// Stream to disk while answering bidirectional @PJL INFO / ECHO queries if sent by real PS/PCL drivers.
	spoolFile, err := os.CreateTemp("", "vprinter_recv_*.spool")
	if err != nil {
		s.failedJobs.Add(1)
		s.log.Error("TCP", "임시 스풀 파일 생성 실패: %v", err)
		return
	}
	spoolPath := spoolFile.Name()
	defer func() {
		_ = spoolFile.Close()
		_ = os.Remove(spoolPath)
	}()

	const maxBytes = 512 * 1024 * 1024 // 512 MiB cap
	var totalRead int64
	buf := make([]byte, 32*1024)
	repliedPJL := false

	for {
		n, rErr := conn.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			totalRead += int64(n)
			if totalRead > maxBytes {
				s.failedJobs.Add(1)
				s.log.Error("TCP", "인쇄 데이터 크기 한도(512MB) 초과 (%s)", remote)
				return
			}
			if _, wErr := spoolFile.Write(chunk); wErr != nil {
				s.failedJobs.Add(1)
				s.log.Error("TCP", "스풀 기록 실패: %v", wErr)
				return
			}
			// Reply once to bidirectional PJL status/ID probes so bidirectional drivers never stall.
			if !repliedPJL && totalRead <= 64*1024 && bytes.Contains(chunk, []byte("@PJL")) {
				if reply := buildBidirectionalPJLReply(chunk); len(reply) > 0 {
					_, _ = conn.Write(reply)
					repliedPJL = true
				}
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			s.failedJobs.Add(1)
			s.log.Error("TCP", "스트림 읽기 실패 (%s): %v", remote, rErr)
			return
		}
	}
	_ = spoolFile.Close()
	// CRITICAL: Close the TCP 9100 connection IMMEDIATELY once all bytes are received from Windows Spooler
	// so Windows Print Queue marks transmission complete right away and never hangs during conversion or Save-As dialog!
	closeConnNow()

	if totalRead == 0 {
		s.log.Warn("TCP", "빈 연결 무시 (%s)", remote)
		return
	}

	raw, err := os.ReadFile(spoolPath)
	if err != nil {
		s.failedJobs.Add(1)
		return
	}

	// Ignore pure PJL status queries that contain no page description payload.
	metaCheck := pjl.Parse(raw)
	if metaCheck.Language == pjl.LangUnknown && len(bytes.TrimSpace(pjl.ExtractPayload(raw, metaCheck))) == 0 {
		s.log.Info("PJL", "양방향 상태 조회 패킷 응답 완료 (%d bytes, %s)", totalRead, remote)
		return
	}

	s.log.Info("TCP", "인쇄 데이터 수신 완료: %d bytes (수신IP=%s, 프린터=%s)", len(raw), localIP, spoolPrn)
	_, err = s.ProcessJob(ctx, raw, JobContext{
		FallbackName: spoolDoc,
		PrinterName:  spoolPrn,
		LocalIP:      localIP,
		RemoteAddr:   remote,
		Protocol:     "RAW:9100",
	})
	if err != nil {
		s.log.Error("CONV", "변환 실패: %v", err)
	}
}

func buildBidirectionalPJLReply(chunk []byte) []byte {
	upper := bytes.ToUpper(chunk)
	var out bytes.Buffer
	if bytes.Contains(upper, []byte("@PJL INFO ID")) {
		out.WriteString("@PJL INFO ID\r\n\"VPrinter Virtual IP Laser PS/PCL\"\r\n\x0c")
	}
	if bytes.Contains(upper, []byte("@PJL INFO STATUS")) {
		out.WriteString("@PJL INFO STATUS\r\nCODE=10001\r\nDISPLAY=\"Ready\"\r\nONLINE=TRUE\r\n\x0c")
	}
	if idx := bytes.Index(upper, []byte("@PJL ECHO")); idx >= 0 {
		line := chunk[idx:]
		if nl := bytes.IndexAny(line, "\r\n"); nl >= 0 {
			line = line[:nl]
		}
		out.Write(line)
		out.WriteString("\r\n\x0c")
	}
	return out.Bytes()
}

func stripTrailingExt(name, ext string) string {
	ext = "." + strings.TrimPrefix(strings.ToLower(ext), ".")
	if strings.HasSuffix(strings.ToLower(name), ext) && len(name) > len(ext) {
		return name[:len(name)-len(ext)]
	}
	return name
}

// ProcessRawJob preserves the simple signature used by manual uploads and existing tests.
func (s *Server) ProcessRawJob(ctx context.Context, raw []byte, fallbackName string) (config.HistoryItem, error) {
	return s.ProcessJob(ctx, raw, JobContext{
		FallbackName: fallbackName,
		Protocol:     "RAW:9100",
	})
}

// ProcessJob parses PJL/PDL from raw bytes, selects the bound or active profile, and converts to PDF/JPG/PNG/etc.
func (s *Server) ProcessJob(ctx context.Context, raw []byte, jctx JobContext) (config.HistoryItem, error) {
	s.activeConv.Add(1)
	defer s.activeConv.Add(-1)
	s.totalJobs.Add(1)

	cfg := s.cfgMgr.Get()
	prof := s.cfgMgr.ProfileForJob(jctx.PrinterName, jctx.LocalIP)
	meta := pjl.Parse(raw)

	docTitle := meta.JobName
	if !pjl.IsWeakJobName(jctx.FallbackName) && (pjl.IsWeakJobName(docTitle) || strings.TrimSpace(jctx.FallbackName) != "") {
		if pjl.IsWeakJobName(docTitle) {
			docTitle = strings.TrimSpace(jctx.FallbackName)
		} else if len([]rune(jctx.FallbackName)) > len([]rune(docTitle)) {
			docTitle = strings.TrimSpace(jctx.FallbackName)
		}
	}
	if strings.TrimSpace(docTitle) == "" {
		docTitle = "print_job"
	}
	outExt := converter.OutputExt(prof.OutputFormat)
	docTitle = stripTrailingExt(docTitle, outExt)
	docTitle = stripTrailingExt(docTitle, ".pdf")

	prnLabel := jctx.PrinterName
	if prnLabel == "" {
		prnLabel = "VPrinter"
	}
	cleanDoc := config.ApplyDocNameRules(docTitle, prof.DocNameReplace)
	now := time.Now()
	saveDir := config.ExpandPathPlaceholders(prof.SaveDir, cleanDoc, prnLabel, now)
	baseName := config.SanitizeFilename(config.ExpandPathPlaceholders(prof.FileTemplate, cleanDoc, prnLabel, now))
	baseName = stripTrailingExt(baseName, outExt)

	s.log.Info("PJL", "프로토콜=%s 언어=%s 프린터=%q 문서명=%q → 프로필=%q 포맷=%s",
		jctx.Protocol, meta.Language, prnLabel, docTitle, prof.Name, prof.OutputFormat)

	tmpDir, err := os.MkdirTemp("", "vprinter_job_*")
	if err != nil {
		s.failedJobs.Add(1)
		return config.HistoryItem{}, err
	}
	defer os.RemoveAll(tmpDir)

	if prof.KeepRawSpool {
		_ = os.MkdirAll(saveDir, 0o755)
		rawPath := config.UniqueFilePath(saveDir, baseName+"_raw", ".prn")
		if wErr := os.WriteFile(rawPath, raw, 0o644); wErr == nil {
			s.log.Info("SPOOL", "원본 스풀 백업 저장: %s", rawPath)
		}
	}

	var inputBytes []byte
	if meta.Language == pjl.LangPostScript || meta.Language == pjl.LangPDF {
		inputBytes = pjl.ExtractPayload(raw, meta)
	} else {
		inputBytes = raw
	}
	inPath := filepath.Join(tmpDir, "input.dat")
	if err := os.WriteFile(inPath, inputBytes, 0o644); err != nil {
		s.failedJobs.Add(1)
		return config.HistoryItem{}, err
	}

	eng := converter.New(cfg.GhostscriptExe, cfg.GhostPCLExe)
	midPDF := filepath.Join(tmpDir, "converted.pdf")
	if err := eng.StreamToPDFWithOptions(ctx, meta.Language, inPath, midPDF, prof.DPI, !prof.KeepMetadata); err != nil {
		s.failedJobs.Add(1)
		item := s.cfgMgr.AddHistory(config.HistoryItem{
			JobName:     docTitle,
			PrinterName: jctx.PrinterName,
			SourceIP:    jctx.LocalIP,
			Protocol:    jctx.Protocol,
			Language:    string(meta.Language),
			Format:      string(prof.OutputFormat),
			ProfileName: prof.Name,
			Status:      "error",
			ErrorMsg:    err.Error(),
		})
		return item, err
	}

	pageCount := converter.CountPDFPages(midPDF)

	// Combine Mode: queue PDF instead of finalizing immediately
	if cfg.CombineMode && s.combiner != nil {
		qItem, err := s.combiner.Add(cleanDoc, midPDF)
		if err != nil {
			s.failedJobs.Add(1)
			return config.HistoryItem{}, err
		}
		s.log.Info("COMBINE", "병합 대기열에 추가됨: %s (%d페이지, %d bytes)", qItem.JobName, pageCount, qItem.SizeBytes)
		if prof.PlaySound {
			winprinter.PlayDingDong()
		}
		item := s.cfgMgr.AddHistory(config.HistoryItem{
			JobName:     docTitle,
			PrinterName: jctx.PrinterName,
			SourceIP:    jctx.LocalIP,
			Protocol:    jctx.Protocol,
			Language:    string(meta.Language),
			Format:      "queued",
			PageCount:   pageCount,
			SizeBytes:   qItem.SizeBytes,
			ProfileName: prof.Name,
			Status:      "queued",
		})
		s.emitNotify("병합 대기열 추가", fmt.Sprintf("%s (%d페이지)", docTitle, pageCount))
		return item, nil
	}

	jobID := fmt.Sprintf("%d", time.Now().UnixNano())
	cachedPDF := s.savePDFCache(jobID, midPDF)

	var exactPath string
	if prof.SaveMode == "ask" {
		_ = os.MkdirAll(saveDir, 0o755)
		s.saveDialogMu.Lock()
		chosen, ok := winprinter.ShowSaveAsDialog("VPrinter — 다른 이름으로 저장", saveDir, baseName, outExt)
		s.saveDialogMu.Unlock()
		if !ok {
			s.log.Info("SAVE", "사용자가 저장을 취소했습니다: %s", docTitle)
			item := s.cfgMgr.AddHistory(config.HistoryItem{
				ID:          jobID,
				JobName:     docTitle,
				PrinterName: jctx.PrinterName,
				SourceIP:    jctx.LocalIP,
				Protocol:    jctx.Protocol,
				Language:    string(meta.Language),
				Format:      string(prof.OutputFormat),
				PageCount:   pageCount,
				CachedPDF:   cachedPDF,
				ProfileName: prof.Name,
				Status:      "cancelled",
			})
			return item, nil
		}
		exactPath = chosen
	}

	outFiles, err := eng.FinalizeOutput(ctx, midPDF, prof, saveDir, baseName, exactPath)
	if err != nil {
		s.failedJobs.Add(1)
		item := s.cfgMgr.AddHistory(config.HistoryItem{
			ID:          jobID,
			JobName:     docTitle,
			PrinterName: jctx.PrinterName,
			SourceIP:    jctx.LocalIP,
			Protocol:    jctx.Protocol,
			Language:    string(meta.Language),
			Format:      string(prof.OutputFormat),
			PageCount:   pageCount,
			CachedPDF:   cachedPDF,
			ProfileName: prof.Name,
			Status:      "error",
			ErrorMsg:    err.Error(),
		})
		return item, err
	}

	var totalSize int64
	for _, f := range outFiles {
		if st, err := os.Stat(f); err == nil {
			totalSize += st.Size()
		}
	}

	s.log.Info("CONV", "변환 완료 (%s, %d페이지): %v (%d bytes)", prof.OutputFormat, pageCount, outFiles, totalSize)

	item := s.cfgMgr.AddHistory(config.HistoryItem{
		ID:          jobID,
		JobName:     docTitle,
		PrinterName: jctx.PrinterName,
		SourceIP:    jctx.LocalIP,
		Protocol:    jctx.Protocol,
		Language:    string(meta.Language),
		Format:      string(prof.OutputFormat),
		PageCount:   pageCount,
		OutputFiles: outFiles,
		CachedPDF:   cachedPDF,
		SizeBytes:   totalSize,
		ProfileName: prof.Name,
		Status:      "ok",
	})

	if prof.PlaySound {
		winprinter.PlayDingDong()
	}
	if len(outFiles) > 0 {
		s.emitNotify("문서 변환 완료 ("+strings.ToUpper(string(prof.OutputFormat))+")", filepath.Base(outFiles[0]))
	}
	if prof.AutoOpen && len(outFiles) > 0 {
		_ = winprinter.OpenPath(outFiles[0])
	}

	return item, nil
}

func (s *Server) savePDFCache(jobID, srcPDF string) string {
	cacheDir := filepath.Join(s.cfgMgr.ConfigDir(), "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return ""
	}
	dst := filepath.Join(cacheDir, jobID+".pdf")
	b, err := os.ReadFile(srcPDF)
	if err != nil {
		return ""
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		return ""
	}
	return dst
}

// ReExportHistoryJob converts an already-received history item's cached PDF (or existing PDF output)
// into another format (e.g. PDF -> JPG, PDF -> vertically merged JPG, PNG, Image-PDF) on demand.
func (s *Server) ReExportHistoryJob(
	ctx context.Context,
	historyID string,
	targetFormat config.OutputFormat,
	colorMode string,
	imagePageMode string,
	dpi int,
	jpegQuality int,
) (config.HistoryItem, error) {
	orig, ok := s.cfgMgr.GetHistory(historyID)
	if !ok {
		return config.HistoryItem{}, errors.New("인쇄 기록을 찾을 수 없습니다")
	}

	srcPDF := ""
	if orig.CachedPDF != "" {
		if _, err := os.Stat(orig.CachedPDF); err == nil {
			srcPDF = orig.CachedPDF
		}
	}
	if srcPDF == "" {
		for _, f := range orig.OutputFiles {
			if strings.EqualFold(filepath.Ext(f), ".pdf") {
				if _, err := os.Stat(f); err == nil {
					srcPDF = f
					break
				}
			}
		}
	}
	if srcPDF == "" {
		return config.HistoryItem{}, errors.New("원본 캐시 PDF 파일이 더 이상 존재하지 않아 재변환할 수 없습니다")
	}

	cfg := s.cfgMgr.Get()
	prof := s.cfgMgr.ActiveProfile()
	prof.OutputFormat = targetFormat
	if colorMode != "" {
		prof.ColorMode = colorMode
	}
	if imagePageMode != "" {
		prof.ImagePageMode = imagePageMode
	}
	if dpi >= 72 && dpi <= 1200 {
		prof.DPI = dpi
	}
	if jpegQuality >= 1 && jpegQuality <= 100 {
		prof.JPEGQuality = jpegQuality
	}

	eng := converter.New(cfg.GhostscriptExe, cfg.GhostPCLExe)
	cleanDoc := config.ApplyDocNameRules(orig.JobName, prof.DocNameReplace)
	now := time.Now()
	saveDir := config.ExpandPathPlaceholders(prof.SaveDir, cleanDoc, orig.PrinterName, now)
	baseName := config.SanitizeFilename(cleanDoc)
	outExt := converter.OutputExt(prof.OutputFormat)

	var exactPath string
	if prof.SaveMode == "ask" {
		_ = os.MkdirAll(saveDir, 0o755)
		s.saveDialogMu.Lock()
		chosen, okSave := winprinter.ShowSaveAsDialog("VPrinter — 재변환 파일 저장", saveDir, baseName, outExt)
		s.saveDialogMu.Unlock()
		if !okSave {
			return config.HistoryItem{}, errors.New("사용자가 저장을 취소했습니다")
		}
		exactPath = chosen
	}

	outFiles, err := eng.FinalizeOutput(ctx, srcPDF, prof, saveDir, baseName, exactPath)
	if err != nil {
		return config.HistoryItem{}, err
	}

	var totalSize int64
	for _, f := range outFiles {
		if st, err := os.Stat(f); err == nil {
			totalSize += st.Size()
		}
	}

	newID := fmt.Sprintf("%d", time.Now().UnixNano())
	cachedCopy := s.savePDFCache(newID, srcPDF)
	pageCount := converter.CountPDFPages(srcPDF)

	item := s.cfgMgr.AddHistory(config.HistoryItem{
		ID:          newID,
		JobName:     orig.JobName,
		PrinterName: orig.PrinterName,
		SourceIP:    orig.SourceIP,
		Protocol:    "RE-EXPORT",
		Language:    orig.Language,
		Format:      string(prof.OutputFormat),
		PageCount:   pageCount,
		OutputFiles: outFiles,
		CachedPDF:   cachedCopy,
		SizeBytes:   totalSize,
		ProfileName: prof.Name,
		Status:      "ok",
	})
	s.log.Info("CONV", "기록 재변환 완료 (%s → %s): %v", orig.ID, prof.OutputFormat, outFiles)
	if prof.PlaySound {
		winprinter.PlayDingDong()
	}
	return item, nil
}

// FlushCombineQueue merges all queued PDFs and exports them using the active profile.
func (s *Server) FlushCombineQueue(ctx context.Context, customName string) (config.HistoryItem, error) {
	if s.combiner == nil {
		return config.HistoryItem{}, errors.New("병합 대기열이 초기화되지 않았습니다")
	}
	queued := s.combiner.TakeAll()
	if len(queued) == 0 {
		return config.HistoryItem{}, errors.New("병합 대기열이 비어 있습니다")
	}
	defer func() {
		for _, q := range queued {
			_ = os.Remove(q.PDFPath)
		}
	}()

	cfg := s.cfgMgr.Get()
	prof := s.cfgMgr.ActiveProfile()
	eng := converter.New(cfg.GhostscriptExe, cfg.GhostPCLExe)

	tmpDir, err := os.MkdirTemp("", "vprinter_merge_*")
	if err != nil {
		return config.HistoryItem{}, err
	}
	defer os.RemoveAll(tmpDir)

	var pdfs []string
	for _, q := range queued {
		pdfs = append(pdfs, q.PDFPath)
	}
	mergedPDF := filepath.Join(tmpDir, "merged.pdf")
	if err := eng.MergePDFsWithOptions(ctx, pdfs, mergedPDF, !prof.KeepMetadata); err != nil {
		return config.HistoryItem{}, fmt.Errorf("PDF 병합 실패: %w", err)
	}

	pageCount := converter.CountPDFPages(mergedPDF)
	jobID := fmt.Sprintf("%d", time.Now().UnixNano())
	cachedPDF := s.savePDFCache(jobID, mergedPDF)

	docName := customName
	if docName == "" {
		docName = fmt.Sprintf("merged_%d_docs", len(queued))
	}
	cleanDoc := config.ApplyDocNameRules(docName, prof.DocNameReplace)
	now := time.Now()
	saveDir := config.ExpandPathPlaceholders(prof.SaveDir, cleanDoc, "VPrinter", now)
	baseName := config.SanitizeFilename(config.ExpandPathPlaceholders(prof.FileTemplate, cleanDoc, "VPrinter", now))
	outExt := converter.OutputExt(prof.OutputFormat)
	baseName = stripTrailingExt(baseName, outExt)

	var exactPath string
	if prof.SaveMode == "ask" {
		_ = os.MkdirAll(saveDir, 0o755)
		s.saveDialogMu.Lock()
		chosen, ok := winprinter.ShowSaveAsDialog("VPrinter — 병합 파일 다른 이름으로 저장", saveDir, baseName, outExt)
		s.saveDialogMu.Unlock()
		if !ok {
			return config.HistoryItem{}, errors.New("사용자가 저장을 취소했습니다")
		}
		exactPath = chosen
	}

	outFiles, err := eng.FinalizeOutput(ctx, mergedPDF, prof, saveDir, baseName, exactPath)
	if err != nil {
		return config.HistoryItem{}, err
	}

	var totalSize int64
	for _, f := range outFiles {
		if st, err := os.Stat(f); err == nil {
			totalSize += st.Size()
		}
	}

	s.log.Info("COMBINE", "%d개 문서 병합 완료 (%d페이지) → %v", len(queued), pageCount, outFiles)
	item := s.cfgMgr.AddHistory(config.HistoryItem{
		ID:          jobID,
		JobName:     fmt.Sprintf("%s (%d건 병합)", docName, len(queued)),
		Protocol:    "COMBINE",
		Language:    "MERGED",
		Format:      string(prof.OutputFormat),
		PageCount:   pageCount,
		OutputFiles: outFiles,
		CachedPDF:   cachedPDF,
		SizeBytes:   totalSize,
		ProfileName: prof.Name,
		Status:      "ok",
	})

	if prof.PlaySound {
		winprinter.PlayDingDong()
	}
	if len(outFiles) > 0 {
		s.emitNotify("병합 저장 완료", filepath.Base(outFiles[0]))
	}
	if prof.AutoOpen && len(outFiles) > 0 {
		_ = winprinter.OpenPath(outFiles[0])
	}
	return item, nil
}
