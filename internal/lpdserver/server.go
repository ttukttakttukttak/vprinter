package lpdserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"vprinter/internal/logger"
	"vprinter/internal/tcpserver"
	"vprinter/internal/winprinter"
)

// Status describes the live state of the RFC 1179 LPD server.
type Status struct {
	Enabled    bool   `json:"enabled"`
	Listening  bool   `json:"listening"`
	ListenAddr string `json:"listen_addr"`
	ErrorMsg   string `json:"error_msg,omitempty"`
}

// Server implements RFC 1179 Line Printer Daemon (LPR/LPD, TCP port 515)
// so Windows Standard TCP/IP Ports in LPR mode work alongside RAW 9100 ports.
type Server struct {
	tcpSrv *tcpserver.Server
	log    *logger.Logger

	mu         sync.Mutex
	listener   net.Listener
	enabled    bool
	running    bool
	listenAddr string
	errMsg     string
}

// New creates a new LPD server delegating received print streams to tcpSrv.
func New(tcpSrv *tcpserver.Server, log *logger.Logger) *Server {
	return &Server{
		tcpSrv: tcpSrv,
		log:    log,
	}
}

// Sync starts, stops, or rebinds the LPD listener to match (enabled, addr).
func (s *Server) Sync(ctx context.Context, enabled bool, addr string) {
	if strings.TrimSpace(addr) == "" {
		addr = "0.0.0.0:515"
	}
	s.mu.Lock()
	same := s.enabled == enabled && s.listenAddr == addr && (s.running || !enabled)
	s.mu.Unlock()
	if same {
		return
	}

	s.Stop()
	if !enabled {
		s.mu.Lock()
		s.enabled = false
		s.errMsg = ""
		s.mu.Unlock()
		return
	}

	ln, err := listenTCP4(addr)
	if err != nil {
		s.mu.Lock()
		s.enabled = true
		s.running = false
		s.listenAddr = addr
		s.errMsg = err.Error()
		s.mu.Unlock()
		s.log.Warn("LPD", "LPR/LPD 포트(%s) 바인드 건너뜀 (RAW 9100은 정상 동작): %v", addr, err)
		return
	}

	s.mu.Lock()
	s.listener = ln
	s.enabled = true
	s.running = true
	s.listenAddr = ln.Addr().String()
	s.errMsg = ""
	s.mu.Unlock()

	s.log.Info("LPD", "IP 프린터 LPR/LPD(RFC 1179) 서버 시작: %s", ln.Addr().String())

	go func() {
		<-ctx.Done()
		s.Stop()
	}()
	go s.acceptLoop(ctx, ln)
}

func listenTCP4(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err == nil && (host == "0.0.0.0" || strings.Count(host, ".") == 3) {
		if ln, err4 := net.Listen("tcp4", addr); err4 == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", addr)
}

// Stop closes the LPD listener if active.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
	s.running = false
}

// Status returns the current LPD listener status.
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{
		Enabled:    s.enabled,
		Listening:  s.running,
		ListenAddr: s.listenAddr,
		ErrorMsg:   s.errMsg,
	}
}

const (
	maxConcurrentConns = 16
	maxLPDLineBytes    = 8192
)

func readLineBounded(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(line)+len(frag) > maxBytes {
			return nil, errors.New("LPD command line exceeds maximum length")
		}
		line = append(line, frag...)
		if err == nil {
			return line, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(line) > 0 {
			return line, nil
		}
		return nil, err
	}
}

func (s *Server) acceptLoop(ctx context.Context, ln net.Listener) {
	sem := make(chan struct{}, maxConcurrentConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			continue
		}
		select {
		case sem <- struct{}{}:
			go func(c net.Conn) {
				defer func() { <-sem }()
				s.handleConn(ctx, c)
			}(conn)
		default:
			s.log.Warn("LPD", "동시 연결 한도(%d) 초과로 연결 거부 (%s)", maxConcurrentConns, conn.RemoteAddr())
			_ = conn.Close()
		}
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))

	remote := conn.RemoteAddr().String()
	localIP, _, _ := net.SplitHostPort(conn.LocalAddr().String())
	spoolDoc, spoolPrn := winprinter.RecentSpoolerJobInfo()
	if spoolPrn == "" && localIP != "" {
		spoolPrn = winprinter.FindPrinterByHostIP(localIP)
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	cmdLine, err := readLineBounded(br, maxLPDLineBytes)
	if err != nil || len(cmdLine) == 0 {
		return
	}

	cmd := cmdLine[0]
	arg := strings.TrimSpace(string(cmdLine[1:]))

	switch cmd {
	case 0x01: // Print any waiting jobs
		_, _ = conn.Write([]byte{0x00})
		return

	case 0x03, 0x04: // Send queue state (short / long)
		statusText := fmt.Sprintf("VPrinter LPD Queue (%s): Ready and Idle\n", arg)
		_, _ = conn.Write([]byte(statusText))
		return

	case 0x05: // Remove jobs
		_, _ = conn.Write([]byte{0x00})
		return

	case 0x02: // Receive a printer job
		// Acknowledge queue selection
		if _, err := conn.Write([]byte{0x00}); err != nil {
			return
		}
	default:
		return
	}

	var ctrlJobName string
	var dataFiles [][]byte

	const maxDataBytes int64 = 512 * 1024 * 1024
	var totalDataBytes int64

	for {
		subLine, err := readLineBounded(br, maxLPDLineBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			s.log.Warn("LPD", "서브커맨드 읽기 오류 (%s): %v", remote, err)
			break
		}
		if len(subLine) == 0 {
			continue
		}
		subCmd := subLine[0]
		fields := strings.Fields(strings.TrimSpace(string(subLine[1:])))

		switch subCmd {
		case 0x01: // Abort job
			dataFiles = nil
			totalDataBytes = 0
			ctrlJobName = ""
			_, _ = conn.Write([]byte{0x00})

		case 0x02: // Receive control file: <count> <name>
			if len(fields) < 1 {
				return
			}
			count, err := strconv.ParseInt(fields[0], 10, 64)
			if err != nil || count < 0 || count > 1024*1024 {
				return
			}
			if _, err := conn.Write([]byte{0x00}); err != nil {
				return
			}
			ctrlBuf := make([]byte, count)
			if _, err := io.ReadFull(br, ctrlBuf); err != nil {
				return
			}
			// Read trailing 0x00 completion octet
			_, _ = br.ReadByte()
			_, _ = conn.Write([]byte{0x00})

			if parsed := parseLPDControlFile(ctrlBuf); parsed != "" {
				ctrlJobName = parsed
			}

		case 0x03: // Receive data file: <count> <name>
			if len(fields) < 1 {
				return
			}
			count, _ := strconv.ParseInt(fields[0], 10, 64)
			if _, err := conn.Write([]byte{0x00}); err != nil {
				return
			}

			remaining := maxDataBytes - totalDataBytes
			if remaining <= 0 {
				s.log.Warn("LPD", "연결당 데이터 크기 한도(512MB) 초과 (%s)", remote)
				return
			}
			if count > 0 && count <= remaining {
				dataBuf := make([]byte, count)
				if _, err := io.ReadFull(br, dataBuf); err != nil {
					return
				}
				// Optional trailing NUL octet before ACK
				if b, err := br.Peek(1); err == nil && len(b) == 1 && b[0] == 0x00 {
					_, _ = br.ReadByte()
				}
				_, _ = conn.Write([]byte{0x00})
				dataFiles = append(dataFiles, dataBuf)
				totalDataBytes += count
			} else if count > remaining {
				s.log.Warn("LPD", "데이터 파일 크기가 남은 한도(%dB)를 초과함 (%s)", remaining, remote)
				return
			} else {
				// Non-byte-counted LPR mode: Windows sends 0/negative placeholder count and closes connection on EOF.
				rest, err := io.ReadAll(io.LimitReader(br, remaining+1))
				if err != nil {
					return
				}
				if int64(len(rest)) > remaining {
					s.log.Warn("LPD", "비계수 LPR 데이터 크기 한도(512MB) 초과 (%s)", remote)
					return
				}
				dataFiles = append(dataFiles, rest)
				totalDataBytes += int64(len(rest))
				goto doneLoop
			}
		}
	}

doneLoop:
	// Close the LPD socket immediately before conversion / Save-As dialog so Windows Spooler releases the queue right away.
	_ = conn.Close()

	for _, raw := range dataFiles {
		if len(raw) == 0 {
			continue
		}
		fallback := spoolDoc
		if fallback == "" {
			fallback = ctrlJobName
		}
		s.log.Info("LPD", "LPR 인쇄 작업 수신 완료: %d bytes (큐=%s, 문서=%q)", len(raw), arg, fallback)
		_, _ = s.tcpSrv.ProcessJob(ctx, raw, tcpserver.JobContext{
			FallbackName: fallback,
			PrinterName:  spoolPrn,
			LocalIP:      localIP,
			RemoteAddr:   remote,
			Protocol:     "LPD:515",
		})
	}
}

func parseLPDControlFile(ctrl []byte) string {
	var jobName, docName string
	for _, line := range bytes.Split(ctrl, []byte("\n")) {
		line = bytes.TrimRight(line, "\r\x00")
		if len(line) < 2 {
			continue
		}
		code := line[0]
		val := decodeAutoText(line[1:])
		switch code {
		case 'J':
			if jobName == "" {
				jobName = strings.TrimSpace(val)
			}
		case 'N':
			if docName == "" {
				docName = strings.TrimSpace(val)
			}
		}
	}
	if jobName != "" {
		return jobName
	}
	return docName
}

func decodeAutoText(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return winprinter.DecodeCP949(b)
}
