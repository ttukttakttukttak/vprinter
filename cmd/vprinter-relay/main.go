package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type relayConfig struct {
	RawListen          string
	LPDListen          string
	TargetHost         string
	TargetRawPort      int
	TargetLPDPort      int
	DialTimeout        time.Duration
	AllowPublicReflect bool
	MaxConns           int
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

func loadConfig() (relayConfig, error) {
	cfg := relayConfig{
		RawListen:          envOrDefault("RAW_LISTEN", ":9100"),
		LPDListen:          envOrDefault("LPD_LISTEN", ":515"),
		TargetHost:         strings.TrimSpace(envOrDefault("TARGET_HOST", "auto")),
		TargetRawPort:      9100,
		TargetLPDPort:      515,
		DialTimeout:        5 * time.Second,
		AllowPublicReflect: parseBoolEnv("ALLOW_PUBLIC_REFLECT", false),
		MaxConns:           64,
	}
	if cfg.TargetHost == "" {
		cfg.TargetHost = "auto"
	}

	var err error
	if cfg.TargetRawPort, err = parsePortEnv("TARGET_RAW_PORT", 9100); err != nil {
		return cfg, err
	}
	if cfg.TargetLPDPort, err = parsePortEnv("TARGET_LPD_PORT", 515); err != nil {
		return cfg, err
	}
	if v := strings.TrimSpace(os.Getenv("DIAL_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("invalid DIAL_TIMEOUT %q", v)
		}
		cfg.DialTimeout = d
	}
	if v := strings.TrimSpace(os.Getenv("MAX_CONNS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 4096 {
			return cfg, fmt.Errorf("invalid MAX_CONNS %q", v)
		}
		cfg.MaxConns = n
	}
	return cfg, nil
}

func envOrDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func parsePortEnv(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	p, err := strconv.Atoi(v)
	if err != nil || p <= 0 || p > 65535 {
		return 0, fmt.Errorf("invalid %s %q", key, v)
	}
	return p, nil
}

func parseBoolEnv(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func isDisabledListen(addr string) bool {
	addr = strings.TrimSpace(addr)
	return addr == "" || strings.EqualFold(addr, "off")
}

func collectLocalIPs() map[string]struct{} {
	out := make(map[string]struct{})
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			out[addr.Unmap().String()] = struct{}{}
		}
	}
	return out
}

func resolveTarget(remoteAddr string, cfg relayConfig, localIPs map[string]struct{}, targetPort int) (string, error) {
	if targetPort <= 0 || targetPort > 65535 {
		return "", fmt.Errorf("invalid target port: %d", targetPort)
	}

	targetHost := strings.TrimSpace(cfg.TargetHost)
	if targetHost == "" || strings.EqualFold(targetHost, "auto") {
		host, _, err := net.SplitHostPort(remoteAddr)
		if err != nil {
			host = remoteAddr
		}
		addr, err := netip.ParseAddr(strings.TrimSpace(host))
		if err != nil {
			return "", fmt.Errorf("invalid remote IP %q: %w", remoteAddr, err)
		}
		addr = addr.Unmap()

		if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
			return "", fmt.Errorf("refusing unsafe reflection IP: %s", addr)
		}
		if _, isLocal := localIPs[addr.String()]; isLocal {
			return "", fmt.Errorf("refusing reflection loop to local interface IP: %s", addr)
		}
		if !cfg.AllowPublicReflect && !addr.IsPrivate() && !cgnatPrefix.Contains(addr) {
			return "", fmt.Errorf("refusing public IP reflection (set ALLOW_PUBLIC_REFLECT=true to allow): %s", addr)
		}
		targetHost = addr.String()
	}

	return net.JoinHostPort(targetHost, strconv.Itoa(targetPort)), nil
}

func enableKeepAlive(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
}

func closeWrite(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
		return
	}
	type closeWriter interface {
		CloseWrite() error
	}
	if cw, ok := conn.(closeWriter); ok {
		_ = cw.CloseWrite()
	}
}

func proxyConn(client net.Conn, targetAddr string, dialTimeout time.Duration, label string) error {
	start := time.Now()
	clientAddr := client.RemoteAddr().String()
	defer client.Close()

	upstream, err := net.DialTimeout("tcp", targetAddr, dialTimeout)
	if err != nil {
		log.Printf("[%s] dial failed %s -> %s: %v", label, clientAddr, targetAddr, err)
		return err
	}
	defer upstream.Close()

	enableKeepAlive(client)
	enableKeepAlive(upstream)

	var (
		wg      sync.WaitGroup
		txBytes int64
		rxBytes int64
		txErr   error
		rxErr   error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		txBytes, txErr = io.Copy(upstream, client)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		rxBytes, rxErr = io.Copy(client, upstream)
		closeWrite(client)
	}()
	wg.Wait()

	dur := time.Since(start).Round(time.Millisecond)
	if txErr != nil || rxErr != nil {
		log.Printf("[%s] %s -> %s (tx=%dB rx=%dB dur=%s txErr=%v rxErr=%v)", label, clientAddr, targetAddr, txBytes, rxBytes, dur, txErr, rxErr)
		return errors.Join(txErr, rxErr)
	}
	log.Printf("[%s] %s -> %s (tx=%dB rx=%dB dur=%s)", label, clientAddr, targetAddr, txBytes, rxBytes, dur)
	return nil
}

func runListener(ctx context.Context, label, listenAddr string, targetPort int, cfg relayConfig, localIPs map[string]struct{}, connWG *sync.WaitGroup) error {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("%s listen %s: %w", label, listenAddr, err)
	}
	log.Printf("[%s] listening on %s (target_host=%s target_port=%d)", label, ln.Addr().String(), cfg.TargetHost, targetPort)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	go func() {
		maxConns := cfg.MaxConns
		if maxConns <= 0 {
			maxConns = 64
		}
		sem := make(chan struct{}, maxConns)
		for {
			conn, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
					log.Printf("[%s] listener stopped (%s)", label, listenAddr)
					return
				}
				log.Printf("[%s] accept error: %v", label, err)
				continue
			}

			targetAddr, err := resolveTarget(conn.RemoteAddr().String(), cfg, localIPs, targetPort)
			if err != nil {
				log.Printf("[%s] rejected %s: %v", label, conn.RemoteAddr().String(), err)
				_ = conn.Close()
				continue
			}

			select {
			case sem <- struct{}{}:
				connWG.Add(1)
				go func(c net.Conn, dst string) {
					defer connWG.Done()
					defer func() { <-sem }()
					_ = proxyConn(c, dst, cfg.DialTimeout, label)
				}(conn, targetAddr)
			default:
				log.Printf("[%s] rejected %s: max connections (%d) reached", label, conn.RemoteAddr().String(), maxConns)
				_ = conn.Close()
			}
		}
	}()

	return nil
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	if isDisabledListen(cfg.RawListen) && isDisabledListen(cfg.LPDListen) {
		log.Fatalf("both RAW_LISTEN and LPD_LISTEN are disabled")
	}

	localIPs := collectLocalIPs()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var connWG sync.WaitGroup
	started := 0

	if !isDisabledListen(cfg.RawListen) {
		if err := runListener(ctx, "RAW", cfg.RawListen, cfg.TargetRawPort, cfg, localIPs, &connWG); err != nil {
			log.Fatalf("%v", err)
		}
		started++
	}
	if !isDisabledListen(cfg.LPDListen) {
		if err := runListener(ctx, "LPD", cfg.LPDListen, cfg.TargetLPDPort, cfg, localIPs, &connWG); err != nil {
			log.Fatalf("%v", err)
		}
		started++
	}

	log.Printf("vprinter-relay started (%d listeners, allow_public_reflect=%v, dial_timeout=%s, max_conns=%d)", started, cfg.AllowPublicReflect, cfg.DialTimeout, cfg.MaxConns)

	<-ctx.Done()
	log.Printf("shutdown signal received, waiting for active connections...")

	done := make(chan struct{})
	go func() {
		connWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		log.Printf("vprinter-relay stopped cleanly")
	case <-time.After(5 * time.Second):
		log.Printf("vprinter-relay shutdown timed out with active connections")
	}
}
