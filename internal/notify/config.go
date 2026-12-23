package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/allister/allister/internal/netguard"
	"github.com/allister/allister/internal/settings"
)

// SettingsStore is what FromSettings reads (settings.User).
type SettingsStore interface {
	NotifyConfig(ctx context.Context) (settings.NotifyConfig, error)
	NotifySecret(ctx context.Context, field string) (string, error)
}

// settingsConfig is the Config stored in each user's settings.
type settingsConfig struct {
	st func(userID int64) SettingsStore
	hc *http.Client
	// publicOnly names the users whose targets may be reached on public
	// addresses only (nil: nobody).
	publicOnly func(userID int64) bool
}

// Option changes a Config made by FromSettings.
type Option func(*settingsConfig)

// PublicOnly keeps the targets of the users f names off loopback, the local
// network and other non-public addresses (netguard): in Accounts mode a
// user who is not the admin cannot make Allister send requests into the
// host's network. A refused connection is an error wrapping
// netguard.ErrNotPublic that names no address.
func PublicOnly(f func(userID int64) bool) Option {
	return func(c *settingsConfig) { c.publicOnly = f }
}

// errNoUser answers a lookup without a user: nobody's target.
var errNoUser = errors.New("notification without a user")

// FromSettings returns the Config kept in each user's settings (Settings >
// Notifications): st gives user userID's settings (settings.Store.For),
// read again at each delivery so a change applies without a restart. A nil
// hc gives each target a client with a 30-second timeout.
func FromSettings(st func(userID int64) SettingsStore, hc *http.Client, opts ...Option) Config {
	c := &settingsConfig{st: st, hc: hc}
	for _, o := range opts {
		o(c)
	}
	return c
}

// client is the HTTP client of user userID's target.
func (c *settingsConfig) client(userID int64) *http.Client {
	if c.publicOnly == nil || !c.publicOnly(userID) {
		return c.hc
	}
	hc := c.hc
	if hc == nil {
		hc = defaultClient()
	}
	return netguard.PublicOnly(hc)
}

// Enabled reports whether user userID set a target and switched typ on;
// Test is always on. Without a user nothing is.
func (c *settingsConfig) Enabled(ctx context.Context, userID int64, typ string) bool {
	if userID <= 0 {
		return false
	}
	cfg, err := c.st(userID).NotifyConfig(ctx)
	if err != nil || cfg.Target == "" {
		return false
	}
	switch typ {
	case Release:
		return cfg.Release
	case Import:
		return cfg.Import
	case Sync:
		return cfg.Sync
	case Backup:
		return cfg.Backup
	case Sequel:
		return cfg.Sequel
	case Test:
		return true
	}
	return false
}

// Target builds user userID's configured target, nil when none is set. An
// incomplete or no longer valid configuration is an error naming the
// missing part, never a URL or a secret; so is a lookup without a user.
func (c *settingsConfig) Target(ctx context.Context, userID int64) (Target, error) {
	if userID <= 0 {
		return nil, errNoUser
	}
	st := c.st(userID)
	hc := c.client(userID)
	cfg, err := st.NotifyConfig(ctx)
	if err != nil {
		return nil, errors.New("the notification settings cannot be read")
	}
	secret := func(field string) (string, error) {
		v, err := st.NotifySecret(ctx, field)
		if err != nil {
			return "", errors.New("the notification settings cannot be read")
		}
		return v, nil
	}
	valid := func(u string) bool { return u != "" && settings.ValidBackupURL(u, cfg.AllowHTTP) }
	switch cfg.Target {
	case "":
		return nil, nil
	case settings.NotifyTargetGotify:
		if !valid(cfg.GotifyURL) {
			return nil, configError("Gotify", "the server URL is missing or not allowed")
		}
		tok, err := secret("gotify_token")
		if err != nil {
			return nil, err
		}
		if tok == "" {
			return nil, configError("Gotify", "no application token is set")
		}
		return NewGotify(cfg.GotifyURL, tok, cfg.GotifyPriority, hc), nil
	case settings.NotifyTargetNtfy:
		if !valid(cfg.NtfyURL) {
			return nil, configError("ntfy", "the server URL is missing or not allowed")
		}
		if !settings.ValidNtfyTopic(cfg.NtfyTopic) {
			return nil, configError("ntfy", "no topic is set")
		}
		tok, err := secret("ntfy_token")
		if err != nil {
			return nil, err
		}
		return NewNtfy(cfg.NtfyURL, cfg.NtfyTopic, tok, cfg.NtfyPriority, hc), nil
	case settings.NotifyTargetWebhook:
		if !valid(cfg.WebhookURL) {
			return nil, configError("Webhook", "the URL is missing or not allowed")
		}
		sec, err := secret("webhook_secret")
		if err != nil {
			return nil, err
		}
		return NewWebhook(cfg.WebhookURL, sec, hc), nil
	}
	return nil, errors.New("unknown notification target")
}

// configError reports what is missing from the target name's settings.
func configError(name, msg string) error { return fmt.Errorf("%s: %s", name, msg) }
