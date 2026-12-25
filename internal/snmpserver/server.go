package snmpserver

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync"

	"vprinter/internal/logger"
)

// Status describes the live state of the optional UDP 161 SNMP printer status responder.
type Status struct {
	Enabled    bool   `json:"enabled"`
	Listening  bool   `json:"listening"`
	ListenAddr string `json:"listen_addr"`
	ErrorMsg   string `json:"error_msg,omitempty"`
}

// Server answers standard RFC 1157 / RFC 3805 Host-Resources Printer MIB SNMP GetRequest packets
// so Windows Standard TCP/IP Ports with SNMP Status Enabled report "Online / Ready".
type Server struct {
	log *logger.Logger

	mu         sync.Mutex
	conn       net.PacketConn
	enabled    bool
	running    bool
	listenAddr string
	errMsg     string
}

// New creates a new SNMP printer status responder.
func New(log *logger.Logger) *Server {
	return &Server{log: log}
}

// Sync starts, stops, or rebinds the UDP SNMP listener.
func (s *Server) Sync(ctx context.Context, enabled bool, addr string) {
	if strings.TrimSpace(addr) == "" {
		addr = "0.0.0.0:161"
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

	pc, err := net.ListenPacket("udp4", addr)
	if err != nil {
		s.mu.Lock()
		s.enabled = true
		s.running = false
		s.listenAddr = addr
		s.errMsg = err.Error()
		s.mu.Unlock()
		s.log.Warn("SNMP", "UDP 161 SNMP 응답기 바인드 건너뜀: %v", err)
		return
	}

	s.mu.Lock()
	s.conn = pc
	s.enabled = true
	s.running = true
	s.listenAddr = pc.LocalAddr().String()
	s.errMsg = ""
	s.mu.Unlock()

	s.log.Info("SNMP", "IP 프린터 SNMP 상태 응답기 시작: %s (Ready/Idle)", pc.LocalAddr().String())

	go func() {
		<-ctx.Done()
		s.Stop()
	}()
	go s.serveLoop(ctx, pc)
}

// Stop closes the active UDP listener.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	s.running = false
}

// Status returns the current SNMP responder status.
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

func (s *Server) serveLoop(ctx context.Context, pc net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			continue
		}
		if resp := BuildPrinterSNMPResponse(buf[:n]); len(resp) > 0 {
			_, _ = pc.WriteTo(resp, addr)
		}
	}
}

// BuildPrinterSNMPResponse parses an SNMPv1/v2c GetRequest (0xA0) or GetNextRequest (0xA1)
// and returns a valid GetResponse (0xA2) reporting an Idle, Error-Free network printer.
func BuildPrinterSNMPResponse(pkt []byte) []byte {
	tag, msgBody, _, ok := readBER(pkt)
	if !ok || tag != 0x30 {
		return nil
	}
	verTag, verBytes, rest, ok := readBER(msgBody)
	if !ok || verTag != 0x02 {
		return nil
	}
	commTag, commBytes, rest, ok := readBER(rest)
	if !ok || commTag != 0x04 {
		return nil
	}
	pduTag, pduBody, _, ok := readBER(rest)
	if !ok || (pduTag != 0xA0 && pduTag != 0xA1) { // GetRequest or GetNextRequest
		return nil
	}

	reqIDTag, reqIDBytes, pduRest, ok := readBER(pduBody)
	if !ok || reqIDTag != 0x02 {
		return nil
	}
	_, _, pduRest, ok = readBER(pduRest) // error-status
	if !ok {
		return nil
	}
	_, _, pduRest, ok = readBER(pduRest) // error-index
	if !ok {
		return nil
	}
	vbListTag, vbListBody, _, ok := readBER(pduRest)
	if !ok || vbListTag != 0x30 {
		return nil
	}

	const maxVarBinds = 16
	var outVarBinds bytes.Buffer
	cur := vbListBody
	vbCount := 0
	for len(cur) > 0 && vbCount < maxVarBinds {
		vbTag, vbBody, next, ok := readBER(cur)
		if !ok || vbTag != 0x30 {
			break
		}
		cur = next
		vbCount++
		oidTag, oidBytes, _, ok := readBER(vbBody)
		if !ok || oidTag != 0x06 {
			continue
		}
		respOID, valTLV := resolvePrinterOID(oidBytes, pduTag == 0xA1)
		var singleVB bytes.Buffer
		singleVB.Write(encodeBER(0x06, respOID))
		singleVB.Write(valTLV)
		outVarBinds.Write(encodeBER(0x30, singleVB.Bytes()))
	}

	var respPDU bytes.Buffer
	respPDU.Write(encodeBER(0x02, reqIDBytes))
	respPDU.Write(encodeBER(0x02, []byte{0x00})) // error-status: noError(0)
	respPDU.Write(encodeBER(0x02, []byte{0x00})) // error-index: 0
	respPDU.Write(encodeBER(0x30, outVarBinds.Bytes()))

	var fullMsg bytes.Buffer
	fullMsg.Write(encodeBER(0x02, verBytes))
	fullMsg.Write(encodeBER(0x04, commBytes))
	fullMsg.Write(encodeBER(0xA2, respPDU.Bytes())) // GetResponse PDU
	return encodeBER(0x30, fullMsg.Bytes())
}

// Well-known BER-encoded OIDs queried by Windows Standard TCP/IP Port Monitor (tcpmon.dll):
var (
	// 1.3.6.1.2.1.1.1.0 (sysDescr.0)
	oidSysDescr = []byte{0x2b, 0x06, 0x01, 0x02, 0x01, 0x01, 0x01, 0x00}
	// 1.3.6.1.2.1.25.3.2.1.5.1 (hrDeviceStatus.1: 2 = running)
	oidHrDeviceStatus = []byte{0x2b, 0x06, 0x01, 0x02, 0x01, 0x19, 0x03, 0x02, 0x01, 0x05, 0x01}
	// 1.3.6.1.2.1.25.3.5.1.1.1 (hrPrinterStatus.1: 3 = idle)
	oidHrPrinterStatus = []byte{0x2b, 0x06, 0x01, 0x02, 0x01, 0x19, 0x03, 0x05, 0x01, 0x01, 0x01}
	// 1.3.6.1.2.1.25.3.5.1.2.1 (hrPrinterDetectedErrorState.1: 0x00 0x00 = no errors)
	oidHrPrinterError = []byte{0x2b, 0x06, 0x01, 0x02, 0x01, 0x19, 0x03, 0x05, 0x01, 0x02, 0x01}
)

func resolvePrinterOID(oid []byte, isGetNext bool) ([]byte, []byte) {
	if isGetNext && bytes.Equal(oid, []byte{0x2b, 0x06, 0x01, 0x02, 0x01, 0x01}) {
		return oidSysDescr, encodeBER(0x04, []byte("VPrinter Virtual IP Laser PS/PCL"))
	}
	switch {
	case bytes.Equal(oid, oidSysDescr):
		return oid, encodeBER(0x04, []byte("VPrinter Virtual IP Laser PS/PCL"))
	case bytes.Equal(oid, oidHrDeviceStatus):
		return oid, encodeBER(0x02, []byte{0x02}) // running(2)
	case bytes.Equal(oid, oidHrPrinterStatus):
		return oid, encodeBER(0x02, []byte{0x03}) // idle(3)
	case bytes.Equal(oid, oidHrPrinterError):
		return oid, encodeBER(0x04, []byte{0x00, 0x00}) // no error flags
	default:
		return oid, encodeBER(0x02, []byte{0x01})
	}
}

func readBER(b []byte) (tag byte, val []byte, rest []byte, ok bool) {
	if len(b) < 2 {
		return 0, nil, nil, false
	}
	tag = b[0]
	lenByte := b[1]
	pos := 2
	var length int
	if lenByte&0x80 == 0 {
		length = int(lenByte)
	} else {
		numOctets := int(lenByte & 0x7F)
		if numOctets == 0 || numOctets > 4 || pos+numOctets > len(b) {
			return 0, nil, nil, false
		}
		for i := 0; i < numOctets; i++ {
			length = (length << 8) | int(b[pos+i])
		}
		pos += numOctets
	}
	if length < 0 || pos+length > len(b) {
		return 0, nil, nil, false
	}
	return tag, b[pos : pos+length], b[pos+length:], true
}

func encodeBER(tag byte, body []byte) []byte {
	var out bytes.Buffer
	out.WriteByte(tag)
	n := len(body)
	switch {
	case n < 128:
		out.WriteByte(byte(n))
	case n < 256:
		out.WriteByte(0x81)
		out.WriteByte(byte(n))
	default:
		out.WriteByte(0x82)
		out.WriteByte(byte(n >> 8))
		out.WriteByte(byte(n & 0xFF))
	}
	out.Write(body)
	return out.Bytes()
}
