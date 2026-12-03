package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/notify"
	"github.com/allister/allister/internal/settings"
)

// notifyEnv is an env with a real notifier on the settings; the target's
// requests go to srv (TLS), whose answer is status.
type notifyEnv struct {
	*env
	srv *httptest.Server
	n   *notify.Notifier

	mu     sync.Mutex
	status int
	hits   []*http.Request
	bodies []string
}

func newNotifyEnv(t *testing.T) *notifyEnv {
	t.Helper()
	ne := &notifyEnv{env: newEnv(t), status: http.StatusOK}
	ne.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ne.mu.Lock()
		ne.hits = append(ne.hits, r)
		ne.bodies = append(ne.bodies, string(b))
		status := ne.status
		ne.mu.Unlock()
		w.WriteHeader(status)
		// a server that echoes what it was sent: the page must not show it
		_, _ = w.Write([]byte(`{"error":"denied ` + r.Header.Get("X-Gotify-Key") + r.Header.Get("X-Allister-Secret") + `"}`))
	}))
	t.Cleanup(ne.srv.Close)
	ne.n = notify.New(notify.FromSettings(func(int64) notify.SettingsStore { return ne.set }, ne.srv.Client()), nil, func() time.Time { return *ne.now })
	ne.env.srv.deps.Notifier = ne.n
	return ne
}

// postNotify posts form to target and follows the redirect to the
// notifications page.
func (e *env) postNotify(t *testing.T, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.do("POST", target, form, false)
	if rec.Code != http.StatusSeeOther {
		return rec
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/settings/notify") {
		t.Fatalf("redirect to %q", loc)
	}
	return e.getLoc(loc)
}

func (e *env) notifyConfig(t *testing.T) settings.NotifyConfig {
	t.Helper()
	c, err := e.set.NotifyConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *env) notifySecret(t *testing.T, field string) string {
	t.Helper()
	v, err := e.set.NotifySecret(context.Background(), field)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func gotifyForm(u, token string) url.Values {
	return url.Values{"target": {"gotify"}, "gotify_url": {u}, "gotify_token": {token}, "gotify_priority": {""}}
}

func TestNotifySettingsPage(t *testing.T) {
	e := newEnv(t)
	rec := e.get("/settings/notify")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	mustContain(t, body, "<h1", "Notifications", `action="/settings/notify/target"`, `action="/settings/notify/types"`,
		`name="gotify_url"`, `name="ntfy_topic"`, `name="webhook_url"`, `name="allow_http"`)
	// the settings tabs link the page and mark it
	mustContain(t, body, `href="/settings/notify" aria-current="true"`)
	if strings.Contains(body, `action="/settings/notify/test"`) {
		t.Error("test button offered without a target")
	}
	// the General page links it too, through the tabs
	mustContain(t, e.get("/settings").Body.String(), `href="/settings/notify"`)
}

func TestNotifyTargetSave(t *testing.T) {
	e := newNotifyEnv(t)
	rec := e.postNotify(t, "/settings/notify/target", url.Values{
		"target": {"gotify"}, "gotify_url": {"  " + e.srv.URL + "  "}, "gotify_token": {" tok-1 "}, "gotify_priority": {"7"},
		"ntfy_url": {"https://ntfy.sh"}, "ntfy_topic": {"mine"}, "ntfy_priority": {"2"}, "webhook_url": {""},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	mustContain(t, rec.Body.String(), "The notification target was saved.")
	c := e.notifyConfig(t)
	if c.Target != "gotify" || c.GotifyURL != e.srv.URL || c.GotifyPriority != 7 || c.NtfyURL != "https://ntfy.sh" || c.NtfyTopic != "mine" || c.NtfyPriority != 2 {
		t.Fatalf("config %+v", c)
	}
	if v := e.notifySecret(t, "gotify_token"); v != "tok-1" {
		t.Fatalf("token %q", v)
	}
	// the first target starts the release count now; every switch is on
	if !c.ReleaseSince.Equal(*e.now) || !c.Release || !c.Import || !c.Sync || !c.Backup {
		t.Fatalf("first target: %+v", c)
	}
	// saving again with the same server keeps the token and the start
	*e.now = e.now.Add(time.Hour)
	rec = e.postNotify(t, "/settings/notify/target", gotifyForm(e.srv.URL+"/", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("resave status %d: %s", rec.Code, rec.Body)
	}
	if v := e.notifySecret(t, "gotify_token"); v != "tok-1" {
		t.Fatalf("token after resave %q", v)
	}
	if c2 := e.notifyConfig(t); !c2.ReleaseSince.Equal(c.ReleaseSince) {
		t.Fatalf("ReleaseSince moved on a resave: %v", c2.ReleaseSince)
	}
	// "none" switches notifications off but keeps the values
	rec = e.postNotify(t, "/settings/notify/target", url.Values{"target": {"none"}, "gotify_url": {e.srv.URL}})
	if rec.Code != http.StatusOK {
		t.Fatalf("none status %d", rec.Code)
	}
	if c := e.notifyConfig(t); c.Target != "" || c.GotifyURL != e.srv.URL {
		t.Fatalf("none: %+v", c)
	}
	if v := e.notifySecret(t, "gotify_token"); v != "tok-1" {
		t.Fatalf("token after none %q", v)
	}
}

func TestNotifyTargetValidation(t *testing.T) {
	e := newNotifyEnv(t)
	cases := map[string]struct {
		form url.Values
		msg  string
	}{
		"unknown target":   {url.Values{"target": {"email"}}, "Please choose"},
		"gotify no url":    {gotifyForm("", "t"), "Please enter the Gotify server URL."},
		"gotify no token":  {gotifyForm("https://push.example.com", ""), "Please enter the Gotify application token."},
		"plain http":       {gotifyForm("http://push.example.com", "t"), "must start with https://"},
		"http not allowed": {gotifyForm("http://192.168.1.2", "t"), "must start with https://"},
		"user info":        {gotifyForm("https://u:p@push.example.com", "t"), "without a user name or password"},
		"control char":     {gotifyForm("https://push.example.com/\x01", "t"), "control character"},
		"token control":    {gotifyForm("https://push.example.com", "a\x00b"), "control character"},
		"gotify priority":  {url.Values{"target": {"gotify"}, "gotify_url": {"https://push.example.com"}, "gotify_token": {"t"}, "gotify_priority": {"11"}}, "priority must be a number from 0 to 10"},
		"ntfy priority":    {url.Values{"target": {"ntfy"}, "ntfy_url": {"https://ntfy.sh"}, "ntfy_topic": {"x"}, "ntfy_priority": {"x"}}, "priority must be a number from 0 to 5"},
		"ntfy no topic":    {url.Values{"target": {"ntfy"}, "ntfy_url": {"https://ntfy.sh"}}, "Please enter the ntfy topic."},
		"ntfy bad topic":   {url.Values{"target": {"ntfy"}, "ntfy_url": {"https://ntfy.sh"}, "ntfy_topic": {"a/b"}}, "letters, digits"},
		"webhook no url":   {url.Values{"target": {"webhook"}}, "Please enter the webhook URL."},
	}
	for name, tc := range cases {
		rec := e.do("POST", "/settings/notify/target", tc.form, false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d", name, rec.Code)
			continue
		}
		if !strings.Contains(rec.Body.String(), tc.msg) {
			t.Errorf("%s: no %q in the page", name, tc.msg)
		}
		if strings.Contains(rec.Body.String(), "\x01") || strings.Contains(rec.Body.String(), "\x00") {
			t.Errorf("%s: control character shown", name)
		}
	}
	if c := e.notifyConfig(t); c != settings.DefaultNotifyConfig() {
		t.Fatalf("a refused form stored %+v", c)
	}
	// http to a private address with the box ticked is fine
	rec := e.postNotify(t, "/settings/notify/target", url.Values{"target": {"webhook"}, "webhook_url": {"http://192.168.1.2:8080/hook"}, "allow_http": {"1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("private http: %d %s", rec.Code, rec.Body)
	}
	// the refused form shows the posted values again, never the secret
	rec = e.do("POST", "/settings/notify/target", url.Values{"target": {"gotify"}, "gotify_url": {"http://push.example.com/x"}, "gotify_token": {"posted-secret"}}, false)
	body := rec.Body.String()
	mustContain(t, body, `value="http://push.example.com/x"`)
	if strings.Contains(body, "posted-secret") {
		t.Fatal("posted secret shown again")
	}
}

func TestNotifyHostChangeNeedsSecretAgain(t *testing.T) {
	e := newNotifyEnv(t)
	if rec := e.postNotify(t, "/settings/notify/target", gotifyForm("https://a.example.com", "tok")); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	// another host without the token: refused, nothing changes
	rec := e.do("POST", "/settings/notify/target", gotifyForm("https://b.example.com", ""), false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Please enter the Gotify application token again for the new server.")
	if c := e.notifyConfig(t); c.GotifyURL != "https://a.example.com" {
		t.Fatalf("url changed: %+v", c)
	}
	// another port or scheme is another server too
	f := gotifyForm("https://a.example.com:8443", "")
	if rec := e.do("POST", "/settings/notify/target", f, false); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("port change: status %d", rec.Code)
	}
	// the same host with another path keeps the token
	if rec := e.postNotify(t, "/settings/notify/target", gotifyForm("https://a.example.com/gotify/", "")); rec.Code != http.StatusOK {
		t.Fatalf("same host: %d %s", rec.Code, rec.Body)
	}
	// with the token entered again the new host is saved together with it
	if rec := e.postNotify(t, "/settings/notify/target", gotifyForm("https://b.example.com", "tok-b")); rec.Code != http.StatusOK {
		t.Fatalf("new host: %d %s", rec.Code, rec.Body)
	}
	if v := e.notifySecret(t, "gotify_token"); v != "tok-b" {
		t.Fatalf("token %q", v)
	}
	// an optional secret (the webhook's) follows the same rule, also for a
	// type that is not selected
	form := url.Values{"target": {"webhook"}, "webhook_url": {"https://hook.example.com/a"}, "webhook_secret": {"ws"}, "gotify_url": {"https://b.example.com"}}
	if rec := e.postNotify(t, "/settings/notify/target", form); rec.Code != http.StatusOK {
		t.Fatalf("webhook: %d %s", rec.Code, rec.Body)
	}
	form = url.Values{"target": {"webhook"}, "webhook_url": {"https://other.example.com/a"}, "gotify_url": {"https://b.example.com"}}
	rec = e.do("POST", "/settings/notify/target", form, false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("webhook host change: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Please enter the webhook secret again for the new server, or clear it first.")
	form = url.Values{"target": {"webhook"}, "webhook_url": {"https://hook.example.com/a"}, "gotify_url": {"https://c.example.com"}}
	rec = e.do("POST", "/settings/notify/target", form, false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("gotify host change while webhook selected: %d", rec.Code)
	}
	// switching the type back keeps the other type's values and secret
	form = gotifyForm("https://b.example.com", "")
	form.Set("webhook_url", "https://hook.example.com/a")
	if rec := e.postNotify(t, "/settings/notify/target", form); rec.Code != http.StatusOK {
		t.Fatalf("switch back: %d %s", rec.Code, rec.Body)
	}
	if c := e.notifyConfig(t); c.Target != "gotify" || c.WebhookURL != "https://hook.example.com/a" {
		t.Fatalf("switch back: %+v", c)
	}
	if v := e.notifySecret(t, "webhook_secret"); v != "ws" {
		t.Fatalf("webhook secret %q", v)
	}
}

// The scheme is part of the server: https to http on the same private host
// needs the token again.
func TestNotifySchemeChangeNeedsSecretAgain(t *testing.T) {
	e := newNotifyEnv(t)
	f := gotifyForm("https://192.168.1.2", "tok")
	f.Set("allow_http", "1")
	if rec := e.postNotify(t, "/settings/notify/target", f); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	f = gotifyForm("http://192.168.1.2", "")
	f.Set("allow_http", "1")
	rec := e.do("POST", "/settings/notify/target", f, false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Please enter the Gotify application token again for the new server.")
	if c := e.notifyConfig(t); c.GotifyURL != "https://192.168.1.2" {
		t.Fatalf("url changed: %+v", c)
	}
}

func TestNotifyClearSecret(t *testing.T) {
	e := newNotifyEnv(t)
	e.postNotify(t, "/settings/notify/target", gotifyForm("https://a.example.com", "tok"))
	rec := e.postNotify(t, "/settings/notify/clear", url.Values{"field": {"gotify_token"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "The Gotify application token was removed.", "Notifications stop until a new token is saved.")
	if v := e.notifySecret(t, "gotify_token"); v != "" {
		t.Fatalf("token %q", v)
	}
	if rec := e.do("POST", "/settings/notify/clear", url.Values{"field": {"password"}}, false); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown field: %d", rec.Code)
	}
}

func TestNotifyTypes(t *testing.T) {
	e := newNotifyEnv(t)
	e.postNotify(t, "/settings/notify/target", gotifyForm("https://a.example.com", "tok"))
	start := e.notifyConfig(t).ReleaseSince
	*e.now = e.now.Add(time.Hour)
	rec := e.postNotify(t, "/settings/notify/types", url.Values{"import": {"1"}, "backup": {"1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "The notification types were saved.")
	c := e.notifyConfig(t)
	if c.Release || !c.Import || c.Sync || !c.Backup || !c.ReleaseSince.Equal(start) {
		t.Fatalf("types %+v", c)
	}
	if c.GotifyURL != "https://a.example.com" || c.Target != "gotify" {
		t.Fatalf("types changed the target: %+v", c)
	}
	// switching Release on starts the count again now
	*e.now = e.now.Add(time.Hour)
	e.postNotify(t, "/settings/notify/types", url.Values{"release": {"1"}})
	if c := e.notifyConfig(t); !c.Release || !c.ReleaseSince.Equal(*e.now) {
		t.Fatalf("release on: %+v", c)
	}
	// keeping it on does not move it
	later := *e.now
	*e.now = e.now.Add(time.Hour)
	e.postNotify(t, "/settings/notify/types", url.Values{"release": {"1"}, "sync": {"1"}})
	if c := e.notifyConfig(t); !c.ReleaseSince.Equal(later) || !c.Sync {
		t.Fatalf("release kept on: %+v", c)
	}
	body := e.get("/settings/notify").Body.String()
	mustContain(t, body, `name="release" value="1" checked`, `name="sync" value="1" checked`)
	if strings.Contains(body, `name="import" value="1" checked`) {
		t.Fatal("import shown as on")
	}
}

func TestNotifyTestButton(t *testing.T) {
	e := newNotifyEnv(t)
	// without a target the button is refused with a hint
	rec := e.postNotify(t, "/settings/notify/test", url.Values{})
	mustContain(t, rec.Body.String(), "Choose a notification target and save it first.")
	e.postNotify(t, "/settings/notify/target", url.Values{"target": {"webhook"}, "webhook_url": {e.srv.URL + "/hook"}, "webhook_secret": {"zq-hook-pass"}})
	// the switches do not matter for the test
	e.postNotify(t, "/settings/notify/types", url.Values{})
	rec = e.postNotify(t, "/settings/notify/test", url.Values{})
	mustContain(t, rec.Body.String(), "The test notification was sent.", `action="/settings/notify/test"`)
	e.mu.Lock()
	if len(e.hits) != 1 || !strings.Contains(e.bodies[0], `"event":"test"`) {
		t.Fatalf("hits %d %v", len(e.hits), e.bodies)
	}
	e.mu.Unlock()
	// a failure is shown inline; the test does not count as a delivery
	e.mu.Lock()
	e.status = http.StatusUnauthorized
	e.mu.Unlock()
	rec = e.postNotify(t, "/settings/notify/test", url.Values{})
	body := rec.Body.String()
	mustContain(t, body, "The test failed:", "401")
	if strings.Contains(body, "zq-hook-pass") {
		t.Fatal("secret shown in the test result")
	}
	if at, _ := e.n.LastDelivery(1); !at.IsZero() {
		t.Fatal("the test counted as a delivery")
	}
}

func TestNotifyLastDeliveryShown(t *testing.T) {
	e := newNotifyEnv(t)
	e.postNotify(t, "/settings/notify/target", url.Values{"target": {"webhook"}, "webhook_url": {e.srv.URL}})
	mustContain(t, e.get("/settings/notify").Body.String(), "Last delivery", "None yet")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.n.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	e.n.Notify(notify.Event{UserID: 1, Type: notify.Import, Title: "Import finished"})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if at, _ := e.n.LastDelivery(1); !at.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no delivery")
		}
		time.Sleep(time.Millisecond)
	}
	mustContain(t, e.get("/settings/notify").Body.String(), "2026-01-01 12:00 UTC", "Delivered")
}

func TestNotifySettingsSecretsNeverShown(t *testing.T) {
	e := newNotifyEnv(t)
	secrets := map[string]string{"gotify_token": "s3cr3t-gotify", "ntfy_token": "s3cr3t-ntfy", "webhook_secret": "s3cr3t-hook"}
	form := url.Values{"target": {"gotify"}, "gotify_url": {e.srv.URL}, "ntfy_url": {"https://ntfy.sh"}, "ntfy_topic": {"t"}, "webhook_url": {"https://hook.example.com"}}
	for k, v := range secrets {
		form.Set(k, v)
	}
	pages := []*httptest.ResponseRecorder{e.postNotify(t, "/settings/notify/target", form)}
	for k, v := range secrets {
		if got := e.notifySecret(t, k); got != v {
			t.Fatalf("%s = %q", k, got)
		}
	}
	body := e.get("/settings/notify").Body.String()
	for k := range secrets {
		mustContain(t, body, `data-secret-set="`+k+`"`)
	}
	pages = append(pages, e.get("/settings/notify"))
	// a refused form, a failed test (the server echoes the token) and the
	// last delivery note show none of them either
	pages = append(pages, e.do("POST", "/settings/notify/target", gotifyForm("https://other.example.com", ""), false))
	e.mu.Lock()
	e.status = http.StatusForbidden
	e.mu.Unlock()
	pages = append(pages, e.postNotify(t, "/settings/notify/test", url.Values{}))
	pages = append(pages, e.get("/settings/backup"), e.get("/settings"))
	for i, p := range pages {
		for k, v := range secrets {
			if strings.Contains(p.Body.String(), v) {
				t.Errorf("page %d shows %s", i, k)
			}
		}
	}
}

// fakeSequels stands in for notify.SequelChecker.
type fakeSequels struct {
	err    error
	calls  int
	users  []int64 // the user of each call
	status notify.SequelStatus
}

func (f *fakeSequels) CheckNow(_ context.Context, userID int64) error {
	f.calls++
	f.users = append(f.users, userID)
	return f.err
}
func (f *fakeSequels) Status(_ context.Context, userID int64) notify.SequelStatus {
	f.users = append(f.users, userID)
	return f.status
}

func TestNotifySequelSwitch(t *testing.T) {
	e := newEnv(t)
	body := e.get("/settings/notify").Body.String()
	mustContain(t, body, `name="sequel" value="1" checked`) // on by default
	e.postNotify(t, "/settings/notify/types", url.Values{"release": {"1"}})
	if e.notifyConfig(t).Sequel {
		t.Fatal("sequel stayed on without the box")
	}
	if strings.Contains(e.get("/settings/notify").Body.String(), `name="sequel" value="1" checked`) {
		t.Fatal("sequel shown as on")
	}
	e.postNotify(t, "/settings/notify/types", url.Values{"sequel": {"1"}})
	if !e.notifyConfig(t).Sequel {
		t.Fatal("sequel not saved")
	}
	mustContain(t, e.get("/settings/notify").Body.String(), `name="sequel" value="1" checked`)
}

func TestNotifySequelCheckNow(t *testing.T) {
	e := newEnv(t)
	// without a checker the route does not exist
	if rec := e.do("POST", "/settings/notify/sequels/check", url.Values{}, false); rec.Code != http.StatusNotFound {
		t.Fatalf("no checker: %d", rec.Code)
	}
	f := &fakeSequels{}
	e.srv.deps.SequelChecks = f
	body := e.postNotify(t, "/settings/notify/sequels/check", url.Values{}).Body.String()
	mustContain(t, body, "The sequel check was started.", `action="/settings/notify/sequels/check"`)
	if f.calls != 1 || slices.Contains(f.users, 0) || !slices.Contains(f.users, 1) {
		t.Fatalf("calls %d, users %v", f.calls, f.users)
	}
	f.err = notify.ErrSequelRunning
	mustContain(t, e.postNotify(t, "/settings/notify/sequels/check", url.Values{}).Body.String(), "A sequel check is already running.")
	f.err = notify.ErrSequelOff
	mustContain(t, e.postNotify(t, "/settings/notify/sequels/check", url.Values{}).Body.String(), "Switch on new sequel alerts and choose a notification target first.")
	// htmx gets the note with 409, not a redirect
	rec := e.do("POST", "/settings/notify/sequels/check", url.Values{}, true)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Switch on new sequel alerts") {
		t.Fatalf("htmx: %d %q", rec.Code, rec.Body.String())
	}
}

func TestNotifySequelStatusLine(t *testing.T) {
	e := newEnv(t)
	f := &fakeSequels{}
	e.srv.deps.SequelChecks = f
	mustContain(t, e.get("/settings/notify").Body.String(), "Not run yet")
	f.status = notify.SequelStatus{LastRun: time.Date(2026, 11, 30, 9, 5, 0, 0, time.UTC), Asked: 12, Found: 3}
	mustContain(t, e.get("/settings/notify").Body.String(), "Last sequel check: 2026-11-30 09:05 UTC", "asked 12", "found 3")
	// shown in the configured time zone (09:05 UTC is 10:05 in Berlin in November)
	if err := e.set.SetTimeZone(context.Background(), "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	body := e.get("/settings/notify").Body.String()
	mustContain(t, body, "Last sequel check: 2026-11-30 10:05 CET")
	if strings.Contains(body, "09:05") {
		t.Fatal("UTC time shown")
	}
	f.status.Running = true
	body = e.get("/settings/notify").Body.String()
	mustContain(t, body, "Checking for sequels…")
	if strings.Contains(body, "Not run yet") {
		t.Fatal("both lines shown")
	}
}
