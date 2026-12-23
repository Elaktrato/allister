package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runEnv points run at fresh data and backup folders and a free port, and
// returns the base URL.
func runEnv(t *testing.T) (base, dataDir string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	dataDir, backupDir := t.TempDir(), t.TempDir()
	t.Setenv("DATA_DIR", dataDir)
	t.Setenv("BACKUP_DIR", backupDir)
	t.Setenv("PORT", strconv.Itoa(port))
	for _, k := range []string{"TRUSTED_PROXIES", "ALLISTER_RESET_ACCESS", "GOOGLE_BOOKS_API_KEY", "TMDB_API_KEY",
		"IGDB_CLIENT_ID", "IGDB_CLIENT_SECRET", "STEAM_API_KEY", "MAL_CLIENT_ID"} {
		t.Setenv(k, "")
	}
	return "http://127.0.0.1:" + strconv.Itoa(port), dataDir
}

// TestRunServesAndStopsOnSignal starts the whole application, waits for
// /healthz, checks a page and a stale restore spool removed at start, then
// stops it with SIGINT the way `docker stop` does and expects a clean
// return.
func TestRunServesAndStopsOnSignal(t *testing.T) {
	base, dataDir := runEnv(t)
	tmp := filepath.Join(dataDir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(tmp, "restore-123.zip")
	if err := os.WriteFile(spool, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- run() }()

	client := &http.Client{Timeout: 5 * time.Second}
	get := func(path string) (int, string, error) {
		resp, err := client.Get(base + path)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), err
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		code, body, err := get("/healthz")
		if err == nil && code == http.StatusOK && body == "ok" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("run returned before serving: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no healthy answer: %d %q %v", code, body, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, body, err := get("/"); err != nil || code != http.StatusOK || !strings.Contains(body, "<html") {
		t.Errorf("home page: %d %v (%d bytes)", code, err, len(body))
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Errorf("restore spool left at start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "allister.db")); err != nil {
		t.Errorf("database not created: %v", err)
	}

	// run's signal.NotifyContext is registered (it served), so the signal
	// goes to it rather than ending the test binary
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after SIGINT = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not stop after SIGINT")
	}
	if _, _, err := get("/healthz"); err == nil {
		t.Error("still serving after run returned")
	}
}

// TestRunRefusesBadSettings: a TRUSTED_PROXIES or ALLISTER_RESET_ACCESS
// value that does not parse stops the start with an error naming it.
func TestRunRefusesBadSettings(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"TRUSTED_PROXIES", "not-a-network"},
		{"ALLISTER_RESET_ACCESS", "maybe"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			runEnv(t)
			t.Setenv(tc.key, tc.value)
			err := run()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("run = %v, want an error naming %s", err, tc.key)
			}
		})
	}
}

// TestRunRefusesAnUnusableDataDir: DATA_DIR that is a file stops the start.
func TestRunRefusesAnUnusableDataDir(t *testing.T) {
	runEnv(t)
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", f)
	if err := run(); err == nil {
		t.Fatal("run started with DATA_DIR on a file")
	}
}
