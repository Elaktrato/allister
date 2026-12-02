package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var sendAt = time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC)

// captured is one request a test server saw.
type captured struct {
	method, path string
	header       http.Header
	body         []byte
}

// recorder starts a server that answers status and records the requests.
func recorder(t *testing.T, status int, answer string) (*httptest.Server, *[]captured) {
	t.Helper()
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, captured{method: r.Method, path: r.URL.EscapedPath() + query(r), header: r.Header.Clone(), body: b})
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func query(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return ""
	}
	return "?" + r.URL.RawQuery
}

func one(t *testing.T, got *[]captured) captured {
	t.Helper()
	if len(*got) != 1 {
		t.Fatalf("requests = %d, want 1", len(*got))
	}
	return (*got)[0]
}

func TestGotifyRequest(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, `{"id":1}`)
	g := NewGotify(srv.URL+"/gotify/", "app-token-123", 7, nil)
	err := g.Send(context.Background(), Event{Type: Release, Title: "Ready", Message: "Line one\nLine two"}, sendAt)
	if err != nil {
		t.Fatal(err)
	}
	r := one(t, got)
	if r.method != http.MethodPost || r.path != "/gotify/message" {
		t.Errorf("request = %s %s, want POST /gotify/message", r.method, r.path)
	}
	if k := r.header.Get("X-Gotify-Key"); k != "app-token-123" {
		t.Errorf("X-Gotify-Key = %q", k)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatalf("body %s: %v", r.body, err)
	}
	want := map[string]any{"title": "Ready", "message": "Line one\nLine two", "priority": float64(7)}
	if fmt.Sprint(body) != fmt.Sprint(want) {
		t.Errorf("body = %v, want %v", body, want)
	}
}

func TestGotifyDefaultPriorityOmitted(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, "")
	if err := NewGotify(srv.URL, "tok", 0, nil).Send(context.Background(), Event{Type: Test, Title: "T", Message: "M"}, sendAt); err != nil {
		t.Fatal(err)
	}
	r := one(t, got)
	if r.path != "/message" {
		t.Errorf("path = %q", r.path)
	}
	if strings.Contains(string(r.body), "priority") {
		t.Errorf("body %s carries a priority; 0 means the application's default", r.body)
	}
}

func TestNtfyRequest(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, "{}")
	n := NewNtfy(srv.URL+"/", "my-topic", "tk_secret", 4, nil)
	if err := n.Send(context.Background(), Event{Type: Import, Title: "Import finished", Message: "Imported 120"}, sendAt); err != nil {
		t.Fatal(err)
	}
	r := one(t, got)
	if r.method != http.MethodPost || r.path != "/my-topic" {
		t.Errorf("request = %s %s, want POST /my-topic", r.method, r.path)
	}
	if h := r.header.Get("Title"); h != "Import finished" {
		t.Errorf("Title = %q", h)
	}
	if h := r.header.Get("Priority"); h != "4" {
		t.Errorf("Priority = %q", h)
	}
	if h := r.header.Get("Authorization"); h != "Bearer tk_secret" {
		t.Errorf("Authorization = %q", h)
	}
	if string(r.body) != "Imported 120" {
		t.Errorf("body = %q", r.body)
	}
}

func TestNtfyOptionalHeadersAndEncodedTitle(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, "")
	n := NewNtfy(srv.URL, "a b/c", "", 0, nil)
	if err := n.Send(context.Background(), Event{Type: Sync, Title: "Fehler: Größe\nzwei", Message: "m"}, sendAt); err != nil {
		t.Fatal(err)
	}
	r := one(t, got)
	if r.path != "/a%20b%2Fc" {
		t.Errorf("path = %q, want the topic escaped as one segment", r.path)
	}
	if _, ok := r.header["Authorization"]; ok {
		t.Error("Authorization sent without a token")
	}
	if _, ok := r.header["Priority"]; ok {
		t.Error("Priority sent although 0 means the server default")
	}
	title := r.header.Get("Title")
	if !strings.HasPrefix(title, "=?utf-8?") {
		t.Errorf("Title = %q, want an RFC 2047 encoded word for non-ASCII text", title)
	}
}

func TestWebhookRequest(t *testing.T) {
	srv, got := recorder(t, http.StatusNoContent, "")
	w := NewWebhook(srv.URL+"/hook?x=1", "s3cret-value", nil)
	if err := w.Send(context.Background(), Event{Type: Backup, Title: "Backup failed", Message: "disk full"}, sendAt); err != nil {
		t.Fatal(err)
	}
	r := one(t, got)
	if r.method != http.MethodPost || r.path != "/hook?x=1" {
		t.Errorf("request = %s %s", r.method, r.path)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if h := r.header.Get("X-Allister-Secret"); h != "s3cret-value" {
		t.Errorf("X-Allister-Secret = %q", h)
	}
	var body map[string]string
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatalf("body %s: %v", r.body, err)
	}
	want := map[string]string{"event": "backup", "title": "Backup failed", "message": "disk full", "time": "2026-12-01T18:30:00Z"}
	if fmt.Sprint(body) != fmt.Sprint(want) {
		t.Errorf("body = %v, want %v", body, want)
	}
}

func TestWebhookWithoutSecret(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, "")
	if err := NewWebhook(srv.URL, "", nil).Send(context.Background(), Event{Type: Test, Title: "t", Message: "m"}, sendAt); err != nil {
		t.Fatal(err)
	}
	if _, ok := one(t, got).header["X-Allister-Secret"]; ok {
		t.Error("X-Allister-Secret sent without a secret")
	}
}

func TestSendersReportStatus(t *testing.T) {
	srv, _ := recorder(t, http.StatusInternalServerError, "<html><body><h1>Oops</h1><p>backend down</p></body></html>")
	err := NewWebhook(srv.URL, "", nil).Send(context.Background(), Event{Type: Test}, sendAt)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 500 {
		t.Fatalf("err = %v, want a StatusError 500", err)
	}
	if !strings.Contains(err.Error(), "Oops backend down") {
		t.Errorf("err = %q, want the cleaned server text", err)
	}
}

func TestSendersDoNotFollowRedirects(t *testing.T) {
	var followed bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	err := NewGotify(srv.URL, "tok", 0, nil).Send(context.Background(), Event{Type: Test}, sendAt)
	if err == nil || followed {
		t.Fatalf("err = %v, followed = %v; a redirect must fail and not carry the token on", err, followed)
	}
}

func TestSendersRefuseBadURLs(t *testing.T) {
	for _, u := range []string{"", "ftp://example.com", "https://", "://bad"} {
		for name, tg := range map[string]Target{
			"gotify":  NewGotify(u, "tok", 0, nil),
			"ntfy":    NewNtfy(u, "topic", "", 0, nil),
			"webhook": NewWebhook(u, "", nil),
		} {
			if err := tg.Send(context.Background(), Event{Type: Test}, sendAt); err == nil {
				t.Errorf("%s(%q): no error", name, u)
			}
		}
	}
	if err := NewNtfy("https://ntfy.example", "", "", 0, nil).Send(context.Background(), Event{Type: Test}, sendAt); err == nil {
		t.Error("ntfy with an empty topic: no error")
	}
}

func TestSendersHideSecrets(t *testing.T) {
	const secret = "very-secret-token-42"
	// The server echoes the request headers and the secret back, as some
	// proxies' error pages do.
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, "denied for %s", secret)
	}))
	defer echo.Close()
	headers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		for k, v := range r.Header {
			_, _ = fmt.Fprintf(w, "%s: %s\n", k, strings.Join(v, ","))
		}
	}))
	defer headers.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	for _, base := range []string{echo.URL, headers.URL, deadURL, "https://user:" + secret + "@[::1]:1"} {
		for name, tg := range map[string]Target{
			"gotify":  NewGotify(base, secret, 0, nil),
			"ntfy":    NewNtfy(base, "topic", secret, 0, nil),
			"webhook": NewWebhook(base, secret, nil),
		} {
			err := tg.Send(context.Background(), Event{Type: Test, Title: "t", Message: "m"}, sendAt)
			if err == nil {
				t.Errorf("%s at %s: no error", name, base)
				continue
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s at %s: error shows the secret: %v", name, base, err)
			}
			for _, s := range []string{fmt.Sprint(tg), fmt.Sprintf("%+v", tg), fmt.Sprintf("%#v", tg)} {
				if strings.Contains(s, secret) {
					t.Errorf("%s: formatting the target shows the secret: %s", name, s)
				}
			}
		}
	}
}

func TestNtfyCapsLongBodyOnRuneBoundary(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, "")
	n := NewNtfy(srv.URL, "t", "", 0, nil)
	msg := strings.Repeat("ö", 3000) // 6000 bytes
	if err := n.Send(context.Background(), Event{Type: Sync, Title: "x", Message: msg}, sendAt); err != nil {
		t.Fatal(err)
	}
	b := string(one(t, got).body)
	if len(b) > 4096 || !strings.HasSuffix(b, "…") || !utf8.ValidString(b) {
		t.Errorf("body = %d bytes, valid %v, suffix ok %v; want <= 4096, valid, ending with an ellipsis", len(b), utf8.ValidString(b), strings.HasSuffix(b, "…"))
	}
	if !strings.HasPrefix(b, "öö") {
		t.Error("body lost its start")
	}
}
