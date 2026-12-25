package webui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"vprinter/internal/config"
	"vprinter/internal/converter"
	"vprinter/internal/logger"
	"vprinter/internal/lpdserver"
	"vprinter/internal/snmpserver"
	"vprinter/internal/tcpserver"
	"vprinter/internal/winprinter"
)

//go:embed index.html
var indexHTML []byte

//go:embed favicon.ico
var faviconICO []byte

//go:embed icon.png
var iconPNG []byte

// Server serves the embedded dashboard and JSON control API.
type Server struct {
	appCtx    context.Context
	cfgMgr    *config.Manager
	log       *logger.Logger
	tcpSrv    *tcpserver.Server
	lpdSrv    *lpdserver.Server
	snmpSrv   *snmpserver.Server
	combiner  *converter.CombineQueue
	quitFn    func()
	boundHost string
	httpSrv   *http.Server
}

// New creates a new Web UI server.
func New(
	appCtx context.Context,
	cfgMgr *config.Manager,
	log *logger.Logger,
	tcpSrv *tcpserver.Server,
	lpdSrv *lpdserver.Server,
	snmpSrv *snmpserver.Server,
	combiner *converter.CombineQueue,
	quitFn func(),
) *Server {
	if appCtx == nil {
		appCtx = context.Background()
	}
	s := &Server{
		appCtx:   appCtx,
		cfgMgr:   cfgMgr,
		log:      log,
		tcpSrv:   tcpSrv,
		lpdSrv:   lpdSrv,
		snmpSrv:  snmpSrv,
		combiner: combiner,
		quitFn:   quitFn,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/favicon.ico", s.handleFavicon)
	mux.HandleFunc("/icon.png", s.handleIconPNG)
	mux.HandleFunc("/manifest.webmanifest", s.handleManifest)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/quick/format", s.handleQuickFormat)
	mux.HandleFunc("/api/quick/color", s.handleQuickColor)
	mux.HandleFunc("/api/quick/dpi", s.handleQuickDPI)
	mux.HandleFunc("/api/quick/profile", s.handleQuickProfile)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/history/preview", s.handleHistoryPreview)
	mux.HandleFunc("/api/history/reexport", s.handleHistoryReExport)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/combine", s.handleCombine)
	mux.HandleFunc("/api/combine/merge", s.handleCombineMerge)
	mux.HandleFunc("/api/combine/clear", s.handleCombineClear)
	mux.HandleFunc("/api/combine/toggle", s.handleCombineToggle)
	mux.HandleFunc("/api/save-mode", s.handleSaveMode)
	mux.HandleFunc("/api/test-sound", s.handleTestSound)
	mux.HandleFunc("/api/convert", s.handleManualConvert)
	mux.HandleFunc("/api/test-print", s.handleTestPrint)
	mux.HandleFunc("/api/system/printers", s.handlePrinters)
	mux.HandleFunc("/api/system/generate-ip", s.handleGenerateIP)
	mux.HandleFunc("/api/system/install-printer", s.handleInstallPrinter)
	mux.HandleFunc("/api/system/uninstall-printer", s.handleUninstallPrinter)
	mux.HandleFunc("/api/system/install-driver", s.handleInstallDriver)
	mux.HandleFunc("/api/system/fix-snmp", s.handleFixSNMP)
	mux.HandleFunc("/api/system/reset-spooler", s.handleResetSpooler)
	mux.HandleFunc("/api/system/printer-profile", s.handlePrinterProfile)
	mux.HandleFunc("/api/system/windows-test-print", s.handleWindowsTestPrint)
	mux.HandleFunc("/api/system/browse-folder", s.handleBrowseFolder)
	mux.HandleFunc("/api/system/browse-inf", s.handleBrowseINF)
	mux.HandleFunc("/api/system/open", s.handleOpenPath)
	mux.HandleFunc("/api/system/quit", s.handleQuit)

	s.httpSrv = &http.Server{
		Handler:           s.securityMiddleware(mux),
		ReadHeaderTimeout: 15 * time.Second,
	}
	return s
}

const maxJSONBodyBytes = 2 << 20 // 2 MiB

func (s *Server) securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")

		if !s.isAllowedHost(r.Host) {
			writeErr(w, http.StatusForbidden, "허용되지 않은 Host 헤더입니다")
			return
		}

		if strings.HasPrefix(r.URL.Path, "/api/") {
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
					writeErr(w, http.StatusForbidden, "허용되지 않은 Origin 요청입니다")
					return
				}
			}
			if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && sfs != "same-origin" && sfs != "none" {
				writeErr(w, http.StatusForbidden, "교차 출처(Cross-Site) API 요청이 차단되었습니다")
				return
			}
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
				if r.Header.Get("X-VPrinter-Request") != "1" {
					writeErr(w, http.StatusForbidden, "필수 보안 헤더(X-VPrinter-Request)가 누락되었습니다")
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAllowedHost(hostPort string) bool {
	host := strings.TrimSpace(hostPort)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	host = strings.ToLower(host)
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	bh := strings.ToLower(strings.Trim(strings.TrimSpace(s.boundHost), "[]"))
	if bh != "" && bh != "0.0.0.0" && bh != "::" && host == bh {
		return true
	}
	return false
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	return json.NewDecoder(r.Body).Decode(dst)
}

// Start listens on preferredAddr (falling back automatically if blocked by Hyper-V/WSL port exclusions)
// and returns the actual bound host:port address.
func (s *Server) Start(ctx context.Context, preferredAddr string) (string, error) {
	candidates := []string{
		preferredAddr,
		"127.0.0.1:9180",
		"127.0.0.1:9188",
		"127.0.0.1:8910",
		"127.0.0.1:0",
	}
	var ln net.Listener
	var lastErr error
	seen := map[string]bool{}
	for _, cand := range candidates {
		cand = strings.TrimSpace(cand)
		if cand == "" || seen[cand] {
			continue
		}
		seen[cand] = true
		l, err := net.Listen("tcp4", cand)
		if err != nil {
			lastErr = err
			s.log.Warn("WEB", "웹 포트 %s 바인드 건너뜀 (%v), 대체 포트를 시도합니다.", cand, err)
			continue
		}
		ln = l
		break
	}
	if ln == nil {
		return "", fmt.Errorf("web ui listen %s: %w", preferredAddr, lastErr)
	}

	actualAddr := ln.Addr().String()
	if h, _, err := net.SplitHostPort(actualAddr); err == nil {
		s.boundHost = h
	}
	s.log.Info("WEB", "관리 대시보드 실행: http://%s", actualAddr)
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(shutCtx)
	}()
	go func() {
		if err := s.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.log.Error("WEB", "HTTP 서버 오류: %v", err)
		}
	}()
	return actualAddr, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(faviconICO)
}

func (s *Server) handleIconPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(iconPNG)
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	_, _ = w.Write([]byte(`{
  "name": "VPrinter 소프트웨어 IP 프린터",
  "short_name": "VPrinter",
  "start_url": "/",
  "display": "standalone",
  "background_color": "#0b1120",
  "theme_color": "#0f172a",
  "icons": [
    { "src": "/icon.png?v=2", "sizes": "256x256", "type": "image/png", "purpose": "any" },
    { "src": "/favicon.ico?v=2", "sizes": "16x16 24x24 32x32 48x48 64x64 128x128 256x256", "type": "image/x-icon" }
  ]
}`))
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgMgr.Get()
	tools := converter.DetectTools(cfg.GhostscriptExe, cfg.GhostPCLExe)
	var lpdSt lpdserver.Status
	if s.lpdSrv != nil {
		lpdSt = s.lpdSrv.Status()
	}
	var snmpSt snmpserver.Status
	if s.snmpSrv != nil {
		snmpSt = s.snmpSrv.Status()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tcp":            s.tcpSrv.Stats(),
		"lpd":            lpdSt,
		"snmp":           snmpSt,
		"tools":          tools,
		"combine_mode":   cfg.CombineMode,
		"combine_count":  len(s.combiner.List()),
		"active_profile": s.cfgMgr.ActiveProfile(),
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.cfgMgr.Get())
	case http.MethodPut, http.MethodPost:
		prev := s.cfgMgr.Get()
		var next config.Config
		if err := decodeJSON(w, r, &next); err != nil {
			writeErr(w, http.StatusBadRequest, "잘못된 JSON 형식입니다: "+err.Error())
			return
		}
		if err := s.cfgMgr.Update(next); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		saved := s.cfgMgr.Get()
		// Hot-reload network listeners if bind settings changed.
		if prev.ListenAddr != saved.ListenAddr {
			if err := s.tcpSrv.Restart(s.appCtx, saved.ListenAddr); err != nil {
				s.log.Error("TCP", "리스너 재바인딩 실패 (%s): %v", saved.ListenAddr, err)
			}
		}
		if s.lpdSrv != nil {
			s.lpdSrv.Sync(s.appCtx, saved.LPDEnabled, saved.LPDAddr)
		}
		if s.snmpSrv != nil {
			s.snmpSrv.Sync(s.appCtx, saved.SNMPEnabled, saved.SNMPAddr)
		}
		s.log.Info("CONFIG", "설정이 저장되었습니다 (활성 프로필: %s)", s.cfgMgr.ActiveProfile().Name)
		writeJSON(w, http.StatusOK, saved)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleQuickFormat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Format config.OutputFormat `json:"format"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetActiveFormat(body.Format); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("CONFIG", "빠른 출력 포맷 변경: %s", body.Format)
	writeJSON(w, http.StatusOK, map[string]any{"format": body.Format})
}

func (s *Server) handleQuickColor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ColorMode string `json:"color_mode"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetActiveColorMode(body.ColorMode); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("CONFIG", "색상 모드 변경: %s", body.ColorMode)
	writeJSON(w, http.StatusOK, map[string]any{"color_mode": body.ColorMode})
}

func (s *Server) handleQuickDPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		DPI int `json:"dpi"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetActiveDPI(body.DPI); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("CONFIG", "출력 해상도(DPI) 변경: %d DPI", body.DPI)
	writeJSON(w, http.StatusOK, map[string]any{"dpi": body.DPI})
}

func (s *Server) handleQuickProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ProfileID string `json:"profile_id"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetActiveProfile(body.ProfileID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active_profile": s.cfgMgr.ActiveProfile()})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.cfgMgr.ListHistory())
	case http.MethodDelete:
		s.cfgMgr.ClearHistory()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleHistoryPreview(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNum < 1 {
		pageNum = 1
	}
	item, ok := s.cfgMgr.GetHistory(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "기록을 찾을 수 없습니다")
		return
	}

	// If cached PDF exists, render the requested page directly via Ghostscript.
	pdfSource := ""
	if item.CachedPDF != "" {
		if _, err := os.Stat(item.CachedPDF); err == nil {
			pdfSource = item.CachedPDF
		}
	}
	if pdfSource == "" {
		for _, f := range item.OutputFiles {
			if strings.EqualFold(filepath.Ext(f), ".pdf") {
				if _, err := os.Stat(f); err == nil {
					pdfSource = f
					break
				}
			}
		}
	}
	if pdfSource != "" {
		cfg := s.cfgMgr.Get()
		eng := converter.New(cfg.GhostscriptExe, cfg.GhostPCLExe)
		jpg, err := eng.RenderPreviewJPEG(r.Context(), pdfSource, pageNum, 150)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(jpg)
		return
	}

	// Fallback: serve direct image output file if present.
	var imgFiles []string
	for _, f := range item.OutputFiles {
		ext := strings.ToLower(filepath.Ext(f))
		if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".bmp" {
			if _, err := os.Stat(f); err == nil {
				imgFiles = append(imgFiles, f)
			}
		}
	}
	if len(imgFiles) > 0 {
		idx := pageNum - 1
		if idx >= len(imgFiles) {
			idx = len(imgFiles) - 1
		}
		http.ServeFile(w, r, imgFiles[idx])
		return
	}

	writeErr(w, http.StatusNotFound, "미리보기 가능한 원본 파일이 없습니다")
}

func (s *Server) handleHistoryReExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ID            string              `json:"id"`
		Format        config.OutputFormat `json:"format"`
		ColorMode     string              `json:"color_mode"`
		ImagePageMode string              `json:"image_page_mode"`
		DPI           int                 `json:"dpi"`
		JPEGQuality   int                 `json:"jpeg_quality"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	item, err := s.tcpSrv.ReExportHistoryJob(
		r.Context(),
		body.ID,
		body.Format,
		body.ColorMode,
		body.ImagePageMode,
		body.DPI,
		body.JPEGQuality,
	)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.log.List())
	case http.MethodDelete:
		s.log.Clear()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleCombine(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": s.cfgMgr.Get().CombineMode,
			"items":   s.combiner.List(),
		})
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeErr(w, http.StatusBadRequest, "id가 필요합니다")
			return
		}
		s.combiner.Remove(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleCombineToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetCombineMode(body.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info("COMBINE", "병합 모드: %v", body.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"enabled": body.Enabled})
}

func (s *Server) handleCombineMerge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	_ = decodeJSON(w, r, &body)
	item, err := s.tcpSrv.FlushCombineQueue(r.Context(), body.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleCombineClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.combiner.Clear()
	s.log.Info("COMBINE", "병합 대기열을 비웠습니다")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSaveMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		SaveMode string `json:"save_mode"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetActiveSaveMode(body.SaveMode); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("CONFIG", "저장 방식 변경: %s", body.SaveMode)
	writeJSON(w, http.StatusOK, map[string]any{"save_mode": body.SaveMode})
}

func (s *Server) handleTestSound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	winprinter.PlayDingDong()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleManualConvert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := r.ParseMultipartForm(128 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "파일 업로드 파싱 실패: "+err.Error())
		return
	}
	f, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "file 필드가 필요합니다")
		return
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, 256<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	base := strings.TrimSuffix(header.Filename, filepath.Ext(header.Filename))
	item, err := s.tcpSrv.ProcessJob(r.Context(), raw, tcpserver.JobContext{
		FallbackName: base,
		Protocol:     "MANUAL",
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleTestPrint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	stats := s.tcpSrv.Stats()
	if !stats.Listening {
		writeErr(w, http.StatusServiceUnavailable, "TCP 프린터 서버가 실행 중이 아닙니다")
		return
	}
	dialAddr := s.tcpSrv.DialLoopbackAddr()
	conn, err := net.DialTimeout("tcp", dialAddr, 3*time.Second)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "TCP 프린터 연결 실패: "+err.Error())
		return
	}
	payload := converter.BuildTestPostScript("VPrinter_TestPage")
	_, writeErrVal := conn.Write(payload)
	_ = conn.Close()
	if writeErrVal != nil {
		writeErr(w, http.StatusInternalServerError, "테스트 데이터 전송 실패: "+writeErrVal.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": len(payload)})
}

func (s *Server) handlePrinters(w http.ResponseWriter, r *http.Request) {
	info := winprinter.GetSystemInfo()
	cfg := s.cfgMgr.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"os":               info.OS,
		"is_admin":         info.IsAdmin,
		"spooler_status":   info.SpoolerStatus,
		"printers":         info.Printers,
		"ports":            info.Ports,
		"driver_details":   info.DriverDetails,
		"drivers":          info.Drivers,
		"inbox_drivers":    info.InboxDrivers,
		"local_ips":        info.LocalIPs,
		"printer_profiles": cfg.PrinterProfiles,
	})
}

func (s *Server) handleGenerateIP(w http.ResponseWriter, r *http.Request) {
	info := winprinter.GetSystemInfo()
	ip := winprinter.GenerateDedicatedLoopbackIP(info.Ports)
	writeJSON(w, http.StatusOK, map[string]any{"ip": ip})
}

func (s *Server) handleInstallPrinter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		winprinter.InstallRequest
		ProfileID string `json:"profile_id"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := winprinter.InstallVirtualPrinter(body.InstallRequest); err != nil {
		s.log.Error("PRINTER", "%v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(body.PrinterName) != "" {
		_ = s.cfgMgr.SetPrinterProfile(body.PrinterName, body.ProfileID)
	}
	s.log.Info("PRINTER", "소프트웨어 IP 프린터 구성 완료: %s (%s:%d, %s)",
		body.PrinterName, body.HostIP, body.PortNumber, body.Protocol)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUninstallPrinter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		PrinterName string `json:"printer_name"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := winprinter.UninstallVirtualPrinter(body.PrinterName); err != nil {
		s.log.Error("PRINTER", "%v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.cfgMgr.SetPrinterProfile(body.PrinterName, "")
	s.log.Info("PRINTER", "프린터 제거 완료: %s", body.PrinterName)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleInstallDriver(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		DriverName string `json:"driver_name"`
		InfPath    string `json:"inf_path"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := winprinter.InstallDriver(body.DriverName, body.InfPath); err != nil {
		s.log.Error("PRINTER", "드라이버 등록 오류: %v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info("PRINTER", "프린터 드라이버 등록 완료: name=%q inf=%q", body.DriverName, body.InfPath)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleFixSNMP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		PortName string `json:"port_name"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := winprinter.DisablePortSNMP(body.PortName); err != nil {
		s.log.Error("PRINTER", "%v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info("PRINTER", "포트 SNMP 비활성화(오프라인 해제) 완료: %s", body.PortName)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleResetSpooler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := winprinter.ResetPrintSpooler(); err != nil {
		s.log.Error("PRINTER", "%v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info("PRINTER", "Windows 인쇄 대기열(스풀러) 강제 초기화 완료")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePrinterProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Key       string `json:"key"`
		ProfileID string `json:"profile_id"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfgMgr.SetPrinterProfile(body.Key, body.ProfileID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("PRINTER", "프린터별 프로필 매핑 업데이트: %s → %s", body.Key, body.ProfileID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWindowsTestPrint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		PrinterName string `json:"printer_name"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := winprinter.PrintWindowsTestPage(body.PrinterName); err != nil {
		s.log.Error("PRINTER", "%v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info("PRINTER", "실제 드라이버 Windows 시험 인쇄 발송: %s", body.PrinterName)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleBrowseFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Apply bool `json:"apply"`
	}
	_ = decodeJSON(w, r, &body)
	chosen, ok := winprinter.ShowBrowseFolderDialog("변환 파일이 저장될 폴더를 선택하세요")
	if !ok || chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	if body.Apply {
		_ = s.cfgMgr.SetActiveSaveDir(chosen)
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": chosen})
}

func (s *Server) handleBrowseINF(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	chosen, ok := winprinter.ShowOpenINFDialog("설치할 실제 프린터 드라이버(.inf) 파일을 선택하세요")
	if !ok || chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": chosen})
}

func (s *Server) handleOpenPath(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Path   string `json:"path"`
		Reveal bool   `json:"reveal"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	target := strings.TrimSpace(body.Path)
	if target == "" {
		writeErr(w, http.StatusBadRequest, "path가 비어 있습니다")
		return
	}
	if hasUnsafePathChars(target) {
		writeErr(w, http.StatusBadRequest, "허용되지 않는 문자가 포함된 경로입니다")
		return
	}
	allowed, isSaveDir := s.isAllowedOpenPath(target)
	if !allowed {
		writeErr(w, http.StatusForbidden, "허용된 저장 폴더 또는 변환 기록 파일만 열 수 있습니다")
		return
	}
	if !body.Reveal && isSaveDir {
		_ = os.MkdirAll(target, 0o755)
	}
	if _, err := os.Stat(target); err != nil {
		writeErr(w, http.StatusNotFound, "파일 또는 폴더가 존재하지 않습니다")
		return
	}
	var err error
	if body.Reveal {
		err = winprinter.RevealInExplorer(target)
	} else {
		err = winprinter.OpenPath(target)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func hasUnsafePathChars(p string) bool {
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '"' {
			return true
		}
	}
	return false
}

func normPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	} else {
		abs = filepath.Clean(abs)
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(abs)
	}
	return abs
}

func isSubPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return rel == "."
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Server) isAllowedOpenPath(target string) (allowed bool, isSaveDir bool) {
	normTarget := normPath(target)
	now := time.Now()

	saveDirs := []string{config.DefaultSaveDir()}
	cfg := s.cfgMgr.Get()
	for _, p := range cfg.Profiles {
		if strings.TrimSpace(p.SaveDir) == "" {
			continue
		}
		saveDirs = append(saveDirs, p.SaveDir)
		expanded := config.ExpandPathPlaceholders(p.SaveDir, "", "", now)
		if expanded != p.SaveDir {
			saveDirs = append(saveDirs, expanded)
		}
	}

	for _, dir := range saveDirs {
		nd := normPath(dir)
		if normTarget == nd {
			return true, true
		}
		if isSubPath(nd, normTarget) {
			return true, false
		}
	}

	for _, item := range s.cfgMgr.ListHistory() {
		for _, f := range item.OutputFiles {
			if strings.TrimSpace(f) != "" && normPath(f) == normTarget {
				return true, false
			}
		}
	}
	return false, false
}

func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if s.quitFn != nil {
		go func() {
			time.Sleep(250 * time.Millisecond)
			s.quitFn()
		}()
	}
}
