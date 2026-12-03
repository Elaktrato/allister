package notify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

// fakeStore serves a notification config and secrets.
type fakeStore struct {
	cfg     settings.NotifyConfig
	cfgErr  error
	secrets map[string]string
}

func (f *fakeStore) NotifyConfig(context.Context) (settings.NotifyConfig, error) {
	return f.cfg, f.cfgErr
}

func (f *fakeStore) NotifySecret(_ context.Context, field string) (string, error) {
	return f.secrets[field], nil
}

// userOne serves st as every user's settings (the single-user tests).
func userOne(st SettingsStore) func(int64) SettingsStore {
	return func(int64) SettingsStore { return st }
}

func TestSettingsConfigEnabled(t *testing.T) {
	ctx := context.Background()
	st := &fakeStore{cfg: settings.DefaultNotifyConfig()}
	c := FromSettings(func(int64) SettingsStore { return st }, nil)
	if c.Enabled(ctx, 1, Release) {
		t.Error("enabled without a target")
	}
	st.cfg.Target = settings.NotifyTargetWebhook
	for _, typ := range []string{Release, Import, Sync, Backup, Sequel, Test} {
		if !c.Enabled(ctx, 1, typ) {
			t.Errorf("%s off by default", typ)
		}
	}
	st.cfg.Release, st.cfg.Import, st.cfg.Sync, st.cfg.Backup, st.cfg.Sequel = false, false, true, false, false
	for typ, want := range map[string]bool{Release: false, Import: false, Sync: true, Backup: false, Sequel: false, Test: true, "other": false} {
		if got := c.Enabled(ctx, 1, typ); got != want {
			t.Errorf("Enabled(%s) = %v, want %v", typ, got, want)
		}
	}
	st.cfgErr = errors.New("broken")
	if c.Enabled(ctx, 1, Sync) {
		t.Error("enabled with an unreadable config")
	}
}

func TestSettingsConfigTargets(t *testing.T) {
	ctx := context.Background()
	type hit struct{ path, key, auth, secret string }
	got := make(chan hit, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		got <- hit{r.URL.Path, r.Header.Get("X-Gotify-Key"), r.Header.Get("Authorization"), r.Header.Get("X-Allister-Secret")}
	}))
	defer srv.Close()
	secrets := map[string]string{"gotify_token": "gt", "ntfy_token": "nt", "webhook_secret": "ws"}
	cases := []struct {
		cfg  settings.NotifyConfig
		want hit
	}{
		{settings.NotifyConfig{Target: settings.NotifyTargetGotify, GotifyURL: srv.URL}, hit{"/message", "gt", "", ""}},
		{settings.NotifyConfig{Target: settings.NotifyTargetNtfy, NtfyURL: srv.URL, NtfyTopic: "topic"}, hit{"/topic", "", "Bearer nt", ""}},
		{settings.NotifyConfig{Target: settings.NotifyTargetWebhook, WebhookURL: srv.URL + "/hook"}, hit{"/hook", "", "", "ws"}},
	}
	for _, tc := range cases {
		c := FromSettings(userOne(&fakeStore{cfg: tc.cfg, secrets: secrets}), srv.Client())
		tg, err := c.Target(ctx, 1)
		if err != nil || tg == nil {
			t.Fatalf("%s: target %v %v", tc.cfg.Target, tg, err)
		}
		if err := tg.Send(ctx, Event{Type: Test, Title: "t"}, time.Now()); err != nil {
			t.Fatalf("%s: send: %v", tc.cfg.Target, err)
		}
		if h := <-got; h != tc.want {
			t.Errorf("%s: request %+v, want %+v", tc.cfg.Target, h, tc.want)
		}
	}
}

func TestSettingsConfigNoTarget(t *testing.T) {
	ctx := context.Background()
	tg, err := FromSettings(userOne(&fakeStore{cfg: settings.DefaultNotifyConfig()}), nil).Target(ctx, 1)
	if tg != nil || err != nil {
		t.Fatalf("no target = %v %v", tg, err)
	}
	if _, err := FromSettings(userOne(&fakeStore{cfgErr: errors.New("x")}), nil).Target(ctx, 1); err == nil {
		t.Fatal("unreadable config without an error")
	}
}

func TestSettingsConfigRefusesIncompleteTargets(t *testing.T) {
	ctx := context.Background()
	for name, cfg := range map[string]settings.NotifyConfig{
		"gotify without token": {Target: settings.NotifyTargetGotify, GotifyURL: "https://g.example.com"},
		"gotify without url":   {Target: settings.NotifyTargetGotify},
		"ntfy without topic":   {Target: settings.NotifyTargetNtfy, NtfyURL: "https://ntfy.sh"},
		"plain http stored":    {Target: settings.NotifyTargetWebhook, WebhookURL: "http://hook.example.com"},
		"unknown":              {Target: "email"},
	} {
		tg, err := FromSettings(userOne(&fakeStore{cfg: cfg}), nil).Target(ctx, 1)
		if err == nil || tg != nil {
			t.Errorf("%s: %v %v", name, tg, err)
			continue
		}
		if strings.Contains(err.Error(), "example.com") {
			t.Errorf("%s: error names the server: %v", name, err)
		}
	}
}
