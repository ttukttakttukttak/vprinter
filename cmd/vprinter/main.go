package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"vprinter/internal/config"
	"vprinter/internal/converter"
	"vprinter/internal/logger"
	"vprinter/internal/lpdserver"
	"vprinter/internal/snmpserver"
	"vprinter/internal/tcpserver"
	"vprinter/internal/tray"
	"vprinter/internal/webui"
	"vprinter/internal/winprinter"
)

func fatalStartup(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	winprinter.ShowMessageBox("VPrinter 실행 오류", msg, true)
	os.Exit(1)
}

func main() {
	// Activate Per-Monitor V2 High-DPI awareness before creating any Win32 window or dialog.
	winprinter.EnableHighDPI()

	var (
		configDir   = flag.String("config", defaultConfigDir(), "설정 및 이력 저장 폴더")
		listenAddr  = flag.String("listen", "", "TCP Raw 프린터 수신 주소 (예: 0.0.0.0:9100)")
		webAddr     = flag.String("web", "", "관리 웹 UI 주소 (예: 127.0.0.1:9180)")
		noBrowser   = flag.Bool("no-browser", false, "시작 시 대시보드 창 자동 열기 비활성화")
		noTray      = flag.Bool("no-tray", false, "시스템 트레이 아이콘 비활성화")
		adminAction = flag.String("admin-action", "", "내부 UAC 관리자 권한 작업 실행 파일")
		installPrn  = flag.String("install-printer", "", "지정한 이름으로 Windows IP 프린터 설치 후 종료")
		driverName  = flag.String("driver", "", "프린터 설치 시 사용할 실제 드라이버 이름")
		hostIP      = flag.String("ip", "127.0.0.1", "프린터 설치 시 연결할 IP 주소")
		portNum     = flag.Int("port", 9100, "프린터 설치 시 포트 번호")
		protocol    = flag.String("protocol", "RAW", "프린터 프로토콜 (RAW 또는 LPR)")
		removePrn   = flag.String("uninstall-printer", "", "지정한 이름의 Windows 가상 프린터 제거 후 종료")
	)
	flag.Parse()

	// Internal UAC self-elevation worker mode
	if *adminAction != "" {
		if err := winprinter.ExecuteAdminActionFile(*adminAction); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if *installPrn != "" {
		err := winprinter.InstallVirtualPrinter(winprinter.InstallRequest{
			PrinterName: *installPrn,
			DriverName:  *driverName,
			HostIP:      *hostIP,
			PortNumber:  *portNum,
			Protocol:    *protocol,
		})
		if err != nil {
			fatalStartup(err.Error())
		}
		fmt.Printf("소프트웨어 IP 프린터 '%s' (%s:%d) 설치가 완료되었습니다.\n", *installPrn, *hostIP, *portNum)
		return
	}

	if *removePrn != "" {
		if err := winprinter.UninstallVirtualPrinter(*removePrn); err != nil {
			fatalStartup(err.Error())
		}
		fmt.Printf("프린터 '%s' 제거가 완료되었습니다.\n", *removePrn)
		return
	}

	cfgMgr, err := config.NewManager(*configDir)
	if err != nil {
		fatalStartup(fmt.Sprintf("설정 로드 실패: %v", err))
	}
	cfg := cfgMgr.Get()
	webBind := cfg.WebAddr
	if *webAddr != "" {
		webBind = *webAddr
	}
	runtimeURLFile := filepath.Join(*configDir, "runtime_web_url.txt")

	// Single-instance guard: if already running, either take over when elevated or open the active dashboard.
	releaseMutex, err := winprinter.AcquireSingleInstance("Local\\VPrinter_SingleInstance_Mutex")
	if err != nil {
		if errors.Is(err, winprinter.ErrAlreadyRunning) {
			liveURL := "http://" + webBind
			if b, rErr := os.ReadFile(runtimeURLFile); rErr == nil && strings.TrimSpace(string(b)) != "" {
				liveURL = strings.TrimSpace(string(b))
			}
			// If user explicitly launched this new process as Administrator while a non-admin tray instance
			// was running, gracefully replace the non-admin background instance so Admin privileges take effect.
			if winprinter.IsCurrentProcessAdmin() && requestNonAdminInstanceQuit(liveURL) {
				for attempt := 0; attempt < 15; attempt++ {
					time.Sleep(200 * time.Millisecond)
					releaseMutex, err = winprinter.AcquireSingleInstance("Local\\VPrinter_SingleInstance_Mutex")
					if err == nil {
						break
					}
				}
			}
			if err != nil {
				if !*noBrowser {
					_ = winprinter.OpenWebDashboard(liveURL)
				}
				return
			}
		} else {
			fatalStartup(fmt.Sprintf("단일 인스턴스 뮤텍스 생성 실패: %v", err))
		}
	}
	defer releaseMutex()

	log := logger.New(600)

	tools := converter.DetectTools(cfg.GhostscriptExe, cfg.GhostPCLExe)
	cfgMgr.SetDetectedTools(tools.GhostscriptPath, tools.GhostPCLPath)
	if tools.GhostscriptOK {
		log.Info("INIT", "Ghostscript 엔진 감지: %s", tools.GhostscriptPath)
	} else {
		log.Warn("INIT", "Ghostscript(gswin64c.exe)를 찾지 못했습니다. 설정 탭에서 경로를 확인하세요.")
	}
	if tools.GhostPCLOK {
		log.Info("INIT", "GhostPCL 엔진 감지: %s", tools.GhostPCLPath)
	}

	combineDir := filepath.Join(*configDir, "combine_queue")
	combiner, err := converter.NewCombineQueue(combineDir)
	if err != nil {
		fatalStartup(fmt.Sprintf("병합 대기열 초기화 실패: %v", err))
	}

	tcpBind := cfg.ListenAddr
	if *listenAddr != "" {
		tcpBind = *listenAddr
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	winprinter.StartSpoolerWatcher(ctx)

	tcpSrv := tcpserver.New(cfgMgr, log, combiner)
	if err := tcpSrv.Start(ctx, tcpBind); err != nil {
		if tcpBind != "127.0.0.1:9100" {
			log.Warn("TCP", "%s 바인드 실패(%v), 127.0.0.1:9100으로 재시도합니다.", tcpBind, err)
			tcpBind = "127.0.0.1:9100"
			err = tcpSrv.Start(ctx, tcpBind)
		}
		if err != nil {
			fatalStartup(fmt.Sprintf(
				"TCP 9100 프린터 포트를 열 수 없습니다 (%s).\n다른 프린터 프로그램이나 서비스가 9100 포트를 사용 중인지 확인 후 종료하고 다시 실행해 주세요.\n\n상세 오류: %v",
				tcpBind, err,
			))
		}
	}

	lpdSrv := lpdserver.New(tcpSrv, log)
	lpdSrv.Sync(ctx, cfg.LPDEnabled, cfg.LPDAddr)

	snmpSrv := snmpserver.New(log)
	snmpSrv.Sync(ctx, cfg.SNMPEnabled, cfg.SNMPAddr)

	webSrv := webui.New(ctx, cfgMgr, log, tcpSrv, lpdSrv, snmpSrv, combiner, stop)
	actualWebBind, err := webSrv.Start(ctx, webBind)
	if err != nil {
		fatalStartup(fmt.Sprintf("관리 웹 UI 서버를 시작할 수 없습니다: %v", err))
	}

	dashboardURL := "http://" + actualWebBind
	_ = os.WriteFile(runtimeURLFile, []byte(dashboardURL), 0o600)
	defer os.Remove(runtimeURLFile)

	if !*noTray {
		trayMgr := tray.Start(ctx, "VPrinter — 소프트웨어 IP 프린터 (PDF·JPG 변환)", tray.Callbacks{
			GetState: func() tray.MenuState {
				curCfg := cfgMgr.Get()
				ap := cfgMgr.ActiveProfile()
				st := tcpSrv.Stats()
				return tray.MenuState{
					ListenSummary: fmt.Sprintf("IP 프린터 수신 중 (%s)", st.ListenAddr),
					ActiveFormat:  ap.OutputFormat,
					SaveAsk:       ap.SaveMode == "ask",
					CombineMode:   curCfg.CombineMode,
				}
			},
			OnOpenUI: func() {
				_ = winprinter.OpenWebDashboard(dashboardURL)
			},
			OnOpenSaveDir: func() {
				ap := cfgMgr.ActiveProfile()
				_ = os.MkdirAll(ap.SaveDir, 0o755)
				_ = winprinter.OpenPath(ap.SaveDir)
			},
			OnTestPrint: func() {
				dial := tcpSrv.DialLoopbackAddr()
				if conn, dErr := net.DialTimeout("tcp", dial, 3*time.Second); dErr == nil {
					_, _ = conn.Write(converter.BuildTestPostScript("VPrinter_Tray_TestPage"))
					_ = conn.Close()
				}
			},
			OnResetSpooler: func() {
				if rErr := winprinter.ResetPrintSpooler(); rErr != nil {
					log.Error("TRAY", "스풀러 초기화 실패: %v", rErr)
				} else {
					log.Info("TRAY", "트레이 메뉴에서 인쇄 대기열 강제 초기화 완료")
				}
			},
			OnSelectFormat: func(f config.OutputFormat) {
				_ = cfgMgr.SetActiveFormat(f)
				log.Info("TRAY", "트레이 메뉴에서 출력 포맷 변경: %s", f)
			},
			OnToggleSaveAsk: func() {
				ap := cfgMgr.ActiveProfile()
				next := "ask"
				if ap.SaveMode == "ask" {
					next = "auto"
				}
				_ = cfgMgr.SetActiveSaveMode(next)
			},
			OnToggleCombine: func() {
				cur := cfgMgr.Get()
				_ = cfgMgr.SetCombineMode(!cur.CombineMode)
			},
			OnExit: func() {
				stop()
			},
		})
		tcpSrv.SetNotifyHook(func(title, msg string) {
			trayMgr.ShowBalloon(title, msg)
		})
	}

	fmt.Printf("VPrinter 실행 중 — Raw 프린터: %s | 관리 대시보드: %s\n", tcpBind, dashboardURL)

	if !*noBrowser {
		_ = winprinter.OpenWebDashboard(dashboardURL)
	}

	<-ctx.Done()
	log.Info("MAIN", "종료 신호 수신, IP 프린터 서버를 안전하게 정리합니다.")
	// Synchronously close all network sockets BEFORE deferred mutex release so an incoming restart never hits WSAEACCES.
	tcpSrv.Stop()
	lpdSrv.Stop()
	snmpSrv.Stop()
}

func defaultConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return filepath.Join(".", "data")
	}
	return filepath.Join(dir, "VPrinter")
}

func requestNonAdminInstanceQuit(liveURL string) bool {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get(liveURL + "/api/system/printers")
	if err != nil {
		return false
	}
	var info struct {
		IsAdmin bool `json:"is_admin"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&info)
	_ = resp.Body.Close()
	if info.IsAdmin {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, liveURL+"/api/system/quit", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-VPrinter-Request", "1")
	qResp, err := client.Do(req)
	if err == nil && qResp != nil {
		_ = qResp.Body.Close()
		return true
	}
	return false
}
