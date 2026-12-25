package main

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

func TestResolveTargetAuto(t *testing.T) {
	cfg := relayConfig{
		TargetHost:         "auto",
		AllowPublicReflect: false,
	}
	localIPs := map[string]struct{}{
		"192.168.1.21": {},
		"192.168.1.22": {},
	}

	allowed := []struct {
		remote string
		port   int
		want   string
	}{
		{"192.168.1.15:54321", 9100, "192.168.1.15:9100"},
		{"10.8.0.3:40000", 515, "10.8.0.3:515"},
		{"172.16.1.10:12345", 9100, "172.16.1.10:9100"},
		{"100.64.0.5:33333", 9100, "100.64.0.5:9100"},
		{"[::ffff:192.168.1.15]:54321", 9100, "192.168.1.15:9100"},
	}
	for _, tc := range allowed {
		got, err := resolveTarget(tc.remote, cfg, localIPs, tc.port)
		if err != nil {
			t.Errorf("resolveTarget(%q) unexpected error: %v", tc.remote, err)
			continue
		}
		if got != tc.want {
			t.Errorf("resolveTarget(%q) = %q, want %q", tc.remote, got, tc.want)
		}
	}

	rejected := []string{
		"127.0.0.1:12345",
		"[::1]:12345",
		"8.8.8.8:12345",
		"192.168.1.21:12345",
		"169.254.1.10:12345",
	}
	for _, remote := range rejected {
		if got, err := resolveTarget(remote, cfg, localIPs, 9100); err == nil {
			t.Errorf("resolveTarget(%q) = %q, want error", remote, got)
		}
	}

	cfgPub := cfg
	cfgPub.AllowPublicReflect = true
	if got, err := resolveTarget("8.8.8.8:12345", cfgPub, localIPs, 9100); err != nil || got != "8.8.8.8:9100" {
		t.Errorf("resolveTarget with AllowPublicReflect=true got (%q, %v), want (8.8.8.8:9100, nil)", got, err)
	}
}

func TestResolveTargetExplicit(t *testing.T) {
	cfg := relayConfig{TargetHost: "192.168.1.15"}
	got, err := resolveTarget("8.8.8.8:12345", cfg, nil, 9100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "192.168.1.15:9100" {
		t.Fatalf("got %q, want 192.168.1.15:9100", got)
	}
}

func TestProxyConnHalfCloseBidirectional(t *testing.T) {
	probe := []byte("\x1b%-12345X@PJL INFO ID\r\n\x1b%-12345X")
	reply := []byte("@PJL INFO ID\r\n\"VPrinter Virtual IP Laser PS/PCL\"\r\n\x0c")

	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upstreamLn.Close()

	upstreamErr := make(chan error, 1)
	upstreamGot := make(chan []byte, 1)
	go func() {
		conn, err := upstreamLn.Accept()
		if err != nil {
			upstreamErr <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		data, err := io.ReadAll(conn)
		if err != nil {
			upstreamErr <- err
			return
		}
		upstreamGot <- data
		_, err = conn.Write(reply)
		upstreamErr <- err
	}()

	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}
	defer relayLn.Close()

	proxyDone := make(chan error, 1)
	go func() {
		c, err := relayLn.Accept()
		if err != nil {
			proxyDone <- err
			return
		}
		proxyDone <- proxyConn(c, upstreamLn.Addr().String(), 2*time.Second, "TEST")
	}()

	client, err := net.DialTimeout("tcp", relayLn.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial relay: %v", err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))

	if _, err := client.Write(probe); err != nil {
		t.Fatalf("client write: %v", err)
	}
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatalf("client CloseWrite: %v", err)
	}

	gotReply, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("client read reply: %v", err)
	}
	if !bytes.Equal(gotReply, reply) {
		t.Fatalf("reply = %q, want %q", gotReply, reply)
	}

	if gotProbe := <-upstreamGot; !bytes.Equal(gotProbe, probe) {
		t.Fatalf("upstream got = %q, want %q", gotProbe, probe)
	}
	if err := <-upstreamErr; err != nil {
		t.Fatalf("upstream err: %v", err)
	}
	if err := <-proxyDone; err != nil {
		t.Fatalf("proxy err: %v", err)
	}
}
