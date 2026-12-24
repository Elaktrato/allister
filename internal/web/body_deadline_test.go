package web

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestSlowBodyIsCutOff: a client that sends headers and then trickles (or
// never sends) its body is cut off after the body deadline (threat model
// T15); a backup restore gets the long one.
func TestSlowBodyIsCutOff(t *testing.T) {
	old := bodyTimeout
	bodyTimeout = 200 * time.Millisecond
	t.Cleanup(func() { bodyTimeout = old })
	if restoreBodyTimeout <= bodyTimeout {
		t.Fatal("the restore deadline is not the longer one")
	}
	h, _, _ := newTestServer(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	_, _ = conn.Write([]byte("POST " + titleLangURL + " HTTP/1.1\r\nHost: allister.test\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 1000\r\n\r\ntitle_lang="))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err == nil {
		resp.Body.Close()
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the slow body held the connection for %s", took)
	}
}

// TestBodyDeadlineClearedAfterBody: once the body is read, a handler may run
// past the body deadline without its request being cancelled.
func TestBodyDeadlineClearedAfterBody(t *testing.T) {
	old := bodyTimeout
	bodyTimeout = 100 * time.Millisecond
	t.Cleanup(func() { bodyTimeout = old })
	srv := httptest.NewServer(bodyDeadline(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case <-r.Context().Done():
			http.Error(w, "cancelled", http.StatusServiceUnavailable)
		case <-time.After(400 * time.Millisecond):
			w.WriteHeader(http.StatusNoContent)
		}
	})))
	defer srv.Close()
	resp, err := http.Post(srv.URL, "text/plain", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status %d: the handler was cancelled by the body deadline", resp.StatusCode)
	}
}
