package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"

	"vprinter/internal/config"
	"vprinter/internal/converter"
	"vprinter/internal/logger"
	"vprinter/internal/tcpserver"
)

func newTestWebServer(t *testing.T) (*Server, *config.Manager) {
	t.Helper()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	combiner, err := converter.NewCombineQueue(filepath.Join(tmp, "queue"))
	if err != nil {
		t.Fatal(err)
	}
	log := logger.New(50)
	tcpSrv := tcpserver.New(cfgMgr, log, combiner)
	srv := New(context.Background(), cfgMgr, log, tcpSrv, nil, nil, combiner, nil)
	srv.boundHost = "127.0.0.1"
	return srv, cfgMgr
}

func TestSecurityMiddleware(t *testing.T) {
	srv, _ := newTestWebServer(t)
	h := srv.httpSrv.Handler

	cases := []struct {
		name       string
		method     string
		target     string
		host       string
		headers    map[string]string
		wantStatus int
	}{
		{
			name:       "dns rebinding host blocked",
			method:     http.MethodGet,
			target:     "/api/status",
			host:       "evil.example:9180",
			wantStatus: http.StatusForbidden,
		},
		{
			name:   "cross-origin blocked",
			method: http.MethodGet,
			target: "/api/status",
			host:   "127.0.0.1:9180",
			headers: map[string]string{
				"Origin": "https://evil.example",
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:   "sec-fetch-site cross-site blocked",
			method: http.MethodGet,
			target: "/api/status",
			host:   "127.0.0.1:9180",
			headers: map[string]string{
				"Sec-Fetch-Site": "cross-site",
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "missing custom header on POST blocked",
			method:     http.MethodPost,
			target:     "/api/logs",
			host:       "127.0.0.1:9180",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "valid GET localhost allowed",
			method:     http.MethodGet,
			target:     "/api/status",
			host:       "127.0.0.1:9180",
			wantStatus: http.StatusOK,
		},
		{
			name:   "valid POST with custom header allowed",
			method: http.MethodPost,
			target: "/api/quick/format",
			host:   "127.0.0.1:9180",
			headers: map[string]string{
				"Origin":             "http://127.0.0.1:9180",
				"Sec-Fetch-Site":     "same-origin",
				"X-VPrinter-Request": "1",
				"Content-Type":       "application/json",
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body *bytes.Reader
			if tc.method == http.MethodPost {
				body = bytes.NewReader([]byte(`{"format":"pdf"}`))
			} else {
				body = bytes.NewReader(nil)
			}
			req := httptest.NewRequest(tc.method, tc.target, body)
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("got status %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("missing X-Content-Type-Options header")
			}
			if rec.Header().Get("X-Frame-Options") != "DENY" {
				t.Fatalf("missing X-Frame-Options header")
			}
		})
	}
}

func TestHandleOpenPathAllowlist(t *testing.T) {
	srv, _ := newTestWebServer(t)
	h := srv.httpSrv.Handler

	forbiddenPath := "/etc/passwd"
	if runtime.GOOS == "windows" {
		forbiddenPath = `C:\Windows\System32\cmd.exe`
	}

	payload, _ := json.Marshal(map[string]any{"path": forbiddenPath, "reveal": false})
	req := httptest.NewRequest(http.MethodPost, "/api/system/open", bytes.NewReader(payload))
	req.Host = "127.0.0.1:9180"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-VPrinter-Request", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for arbitrary path %q, got %d (body=%s)", forbiddenPath, rec.Code, rec.Body.String())
	}

	// Reject paths containing quotes or control characters.
	badPayload, _ := json.Marshal(map[string]any{"path": `C:\temp\a"b.pdf`, "reveal": true})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/system/open", bytes.NewReader(badPayload))
	reqBad.Host = "127.0.0.1:9180"
	reqBad.Header.Set("Content-Type", "application/json")
	reqBad.Header.Set("X-VPrinter-Request", "1")
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)

	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe path chars, got %d", recBad.Code)
	}
}
