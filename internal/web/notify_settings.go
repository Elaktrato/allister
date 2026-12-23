package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/allister/allister/internal/notify"
	"github.com/allister/allister/internal/settings"
)

// notifyPage is the data of Settings > Notifications. Secrets are never
// part of it: only whether each one is set.
type notifyPage struct {
	Error, Notice string
	// target (non-secret fields; priorities as text so a refused form shows
	// what was posted)
	Target, GotifyURL, GotifyPriority string
	NtfyURL, NtfyTopic, NtfyPriority  string
	WebhookURL                        string
	AllowHTTP                         bool
	// the secret inputs: only whether each secret is set
	GotifyToken, NtfyToken, HookSecret notifySecretView
	// the type switches
	Release, Import, Sync, Backup, Sequel bool
	CanTest                               bool
	// the sequel check: shown when a checker is wired; Line is the status
	// line ("" when none)
	CanCheck   bool
	SequelLine string
	// the last delivery: when ("" none yet) and its error ("" delivered)
	LastAt, LastError  string
	MaxGotify, MaxNtfy int
	overlay            func(*notifyPage)
}

// notifySecretView is one secret input of the page.
type notifySecretView struct {
	ID, Field, Label, Noun string
	Set                    bool
}

// notifySecret describes one notification secret.
type notifySecret struct {
	field, label string
	// required: the target does not work without it
	required bool
	// address is the server the secret is sent to
	address func(settings.NotifyConfig) string
}

// notifySecrets are the secrets of the notification targets, by target, in
// the order the form checks them.
var notifySecrets = []struct {
	target string
	notifySecret
}{
	{settings.NotifyTargetGotify, notifySecret{"gotify_token", "Gotify application token", true, func(c settings.NotifyConfig) string { return c.GotifyURL }}},
	{settings.NotifyTargetNtfy, notifySecret{"ntfy_token", "ntfy access token", false, func(c settings.NotifyConfig) string { return c.NtfyURL }}},
	{settings.NotifyTargetWebhook, notifySecret{"webhook_secret", "webhook secret", false, func(c settings.NotifyConfig) string { return c.WebhookURL }}},
}

// notifySecretFor returns the secret stored under field.
func notifySecretFor(field string) (target string, sec notifySecret, ok bool) {
	for _, s := range notifySecrets {
		if s.field == field {
			return s.target, s.notifySecret, true
		}
	}
	return "", notifySecret{}, false
}

// notifyAvailable reports whether the notification settings can be stored.
func (s *server) notifyAvailable() bool { return s.deps.Settings != nil }

// notifyPageFor fills p from the settings and the notifier.
func (s *server) notifyPageFor(ctx context.Context, p notifyPage) notifyPage {
	p.MaxGotify, p.MaxNtfy = settings.MaxGotifyPriority, settings.MaxNtfyPriority
	if err := s.fillNotify(ctx, &p); err != nil {
		log.Printf("notification settings: %s", logSafe(err))
		if p.Error == "" {
			p.Error = "The notification settings could not be read (see the log)."
		}
	}
	if p.overlay != nil {
		p.overlay(&p)
	}
	return p
}

func (s *server) fillNotify(ctx context.Context, p *notifyPage) error {
	set := s.setFor(ctx)
	cfg, err := set.NotifyConfig(ctx)
	if err != nil {
		return err
	}
	p.Target, p.GotifyURL, p.NtfyURL, p.NtfyTopic, p.WebhookURL = cfg.Target, cfg.GotifyURL, cfg.NtfyURL, cfg.NtfyTopic, cfg.WebhookURL
	p.GotifyPriority, p.NtfyPriority = priorityText(cfg.GotifyPriority), priorityText(cfg.NtfyPriority)
	p.AllowHTTP = cfg.AllowHTTP
	p.Release, p.Import, p.Sync, p.Backup, p.Sequel = cfg.Release, cfg.Import, cfg.Sync, cfg.Backup, cfg.Sequel
	p.CanTest = cfg.Target != "" && s.deps.Notifier != nil
	p.GotifyToken = notifySecretView{ID: "gotify-token", Field: "gotify_token", Label: "Application token", Noun: "token"}
	p.NtfyToken = notifySecretView{ID: "ntfy-token", Field: "ntfy_token", Label: "Access token (optional)", Noun: "token"}
	p.HookSecret = notifySecretView{ID: "webhook-secret", Field: "webhook_secret", Label: "Secret (optional)", Noun: "secret"}
	for _, v := range []*notifySecretView{&p.GotifyToken, &p.NtfyToken, &p.HookSecret} {
		stored, err := set.NotifySecret(ctx, v.Field)
		if err != nil {
			return err
		}
		v.Set = stored != ""
	}
	if sc := s.deps.SequelChecks; sc != nil {
		p.CanCheck = true
		p.SequelLine = sequelLine(sc.Status(ctx, set.UserID()), set.TimeLocation(ctx))
	}
	if s.deps.Notifier != nil {
		if at, msg := s.deps.Notifier.LastDelivery(set.UserID()); !at.IsZero() {
			p.LastAt = at.In(set.TimeLocation(ctx)).Format(backupTimeLayout)
			p.LastError = msg
		}
	}
	return nil
}

// sequelLine is the status line of the sequel check.
func sequelLine(st notify.SequelStatus, loc *time.Location) string {
	switch {
	case st.Running:
		return "Checking for sequels…"
	case st.LastRun.IsZero():
		return "Not run yet"
	}
	return fmt.Sprintf("Last sequel check: %s · asked %d · found %d", st.LastRun.In(loc).Format(backupTimeLayout), st.Asked, st.Found)
}

// priorityText shows a priority, "" for the default (0).
func priorityText(p int) string {
	if p == 0 {
		return ""
	}
	return strconv.Itoa(p)
}

// getNotify renders Settings > Notifications (GET /settings/notify), with
// the one-time notice of the POST that redirected here.
func (s *server) getNotify(w http.ResponseWriter, r *http.Request) {
	if !s.notifyAvailable() {
		http.NotFound(w, r)
		return
	}
	var p notifyPage
	if tok := r.URL.Query().Get("done"); tok != "" {
		if fl, ok := s.flashes.take(s.now(), requestUser(r.Context()), tok); ok {
			p.Notice, p.Error = fl.notice, fl.err
		}
	}
	s.render(w, r, "settings_notify", s.notifyPageFor(r.Context(), p))
}

// redirectNotify answers a POST of the page with a redirect to it showing
// notice (or errMsg) once.
func (s *server) redirectNotify(w http.ResponseWriter, r *http.Request, notice, errMsg string) {
	target := "/settings/notify"
	if tok := s.flashes.put(s.now(), requestUser(r.Context()), flash{notice: notice, err: errMsg}); tok != "" {
		target += "?done=" + tok
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// refuseNotify re-renders the page with a 422 and msg; overlay shows the
// posted (non-secret) values.
func (s *server) refuseNotify(w http.ResponseWriter, r *http.Request, msg string, overlay func(*notifyPage)) {
	s.renderStatus(w, r, http.StatusUnprocessableEntity, "settings_notify", s.notifyPageFor(r.Context(), notifyPage{Error: msg, overlay: overlay}))
}

// parsePriority reads a posted priority: "" is 0 (the default), otherwise
// a number from 0 to limit.
func parsePriority(v string, limit int) (int, bool) {
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > limit {
		return 0, false
	}
	return n, true
}

// postNotifyTarget saves the notification target (POST
// /settings/notify/target). Every type keeps its own fields and secret. A
// secret field left empty keeps the stored secret while its type's server
// (scheme, host, port) stays the same, and is refused for another server.
// The first target saved starts the release count (ReleaseSince) now.
func (s *server) postNotifyTarget(w http.ResponseWriter, r *http.Request) {
	if !s.notifyAvailable() {
		http.NotFound(w, r)
		return
	}
	if !parseForm(w, r) {
		return
	}
	ctx := r.Context()
	saved, err := s.setFor(ctx).NotifyConfig(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	form := readNotifyForm(saved, r.PostForm)
	refuse := func(msg string) { s.refuseNotify(w, r, msg, form.show) }
	problem := form.problem()
	if problem == "" {
		if problem, err = s.notifySecretProblem(ctx, saved, form); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	if problem != "" {
		refuse(problem)
		return
	}
	if saved.Target == "" && form.cfg.Target != "" {
		// no release from before the first target counts
		form.cfg.ReleaseSince = s.now()
	}
	// one transaction: a failed write never leaves a new server with the old
	// secret
	if err := s.setFor(ctx).SetNotifyTarget(ctx, form.cfg, form.entered); err != nil {
		log.Printf("notification settings: %s", logSafe(err))
		refuse("These settings could not be saved (see the log).")
		return
	}
	s.redirectNotify(w, r, "The notification target was saved.", "")
}

// notifyForm is the posted target form.
type notifyForm struct {
	cfg settings.NotifyConfig
	// the priorities as typed; problem sets those of cfg
	gotifyPriority, ntfyPriority string
	entered                      map[string]string // the typed secrets, by field
}

// readNotifyForm reads the target form over the saved settings.
func readNotifyForm(saved settings.NotifyConfig, form url.Values) *notifyForm {
	get := func(k string) string { return strings.TrimSpace(form.Get(k)) }
	f := &notifyForm{cfg: saved, gotifyPriority: get("gotify_priority"), ntfyPriority: get("ntfy_priority"), entered: map[string]string{}}
	f.cfg.Target = postedTarget(form)
	f.cfg.GotifyURL, f.cfg.NtfyURL, f.cfg.NtfyTopic, f.cfg.WebhookURL = get("gotify_url"), get("ntfy_url"), get("ntfy_topic"), get("webhook_url")
	f.cfg.AllowHTTP = form.Get("allow_http") == "1"
	for _, sec := range notifySecrets {
		f.entered[sec.field] = get(sec.field)
	}
	return f
}

// show shows the posted values on the page of a refused form.
func (f *notifyForm) show(p *notifyPage) {
	p.Target = shownText(f.cfg.Target)
	p.GotifyURL, p.NtfyURL, p.NtfyTopic, p.WebhookURL = shownText(f.cfg.GotifyURL), shownText(f.cfg.NtfyURL), shownText(f.cfg.NtfyTopic), shownText(f.cfg.WebhookURL)
	p.GotifyPriority, p.NtfyPriority = shownText(f.gotifyPriority), shownText(f.ntfyPriority)
	p.AllowHTTP = f.cfg.AllowHTTP
}

// problem says why the form is refused, "" when it is acceptable, and reads
// the priorities into cfg. The secrets a target needs are
// notifySecretProblem's.
func (f *notifyForm) problem() string {
	switch f.cfg.Target {
	case "", settings.NotifyTargetGotify, settings.NotifyTargetNtfy, settings.NotifyTargetWebhook:
	default:
		return "Please choose where notifications go."
	}
	secrets := make([]labelled, 0, len(notifySecrets))
	for _, sec := range notifySecrets {
		secrets = append(secrets, labelled{"The " + sec.label, f.entered[sec.field]})
	}
	if p := cmp.Or(
		textProblems(maxBackupField, []labelled{
			{"The Gotify server URL", f.cfg.GotifyURL}, {"The Gotify priority", f.gotifyPriority},
			{"The ntfy server URL", f.cfg.NtfyURL}, {"The ntfy topic", f.cfg.NtfyTopic}, {"The ntfy priority", f.ntfyPriority},
			{"The webhook URL", f.cfg.WebhookURL},
		}),
		textProblems(maxBackupSecret, secrets),
		urlProblems(f.cfg.AllowHTTP, []labelled{
			{"The Gotify server URL", f.cfg.GotifyURL}, {"The ntfy server URL", f.cfg.NtfyURL}, {"The webhook URL", f.cfg.WebhookURL},
		}),
		f.readPriorities(),
	); p != "" {
		return p
	}
	if f.cfg.NtfyTopic != "" && !settings.ValidNtfyTopic(f.cfg.NtfyTopic) {
		return "The ntfy topic may hold only letters, digits, - and _ (at most 64)."
	}
	switch {
	case f.cfg.Target == settings.NotifyTargetGotify && f.cfg.GotifyURL == "":
		return "Please enter the Gotify server URL."
	case f.cfg.Target == settings.NotifyTargetNtfy && f.cfg.NtfyURL == "":
		return "Please enter the ntfy server URL."
	case f.cfg.Target == settings.NotifyTargetNtfy && f.cfg.NtfyTopic == "":
		return "Please enter the ntfy topic."
	case f.cfg.Target == settings.NotifyTargetWebhook && f.cfg.WebhookURL == "":
		return "Please enter the webhook URL."
	}
	return ""
}

// readPriorities reads the typed priorities into cfg, or says what is wrong
// with them.
func (f *notifyForm) readPriorities() string {
	var ok bool
	if f.cfg.GotifyPriority, ok = parsePriority(f.gotifyPriority, settings.MaxGotifyPriority); !ok {
		return fmt.Sprintf("The Gotify priority must be a number from 0 to %d (empty for the default).", settings.MaxGotifyPriority)
	}
	if f.cfg.NtfyPriority, ok = parsePriority(f.ntfyPriority, settings.MaxNtfyPriority); !ok {
		return fmt.Sprintf("The ntfy priority must be a number from 0 to %d (empty for the default).", settings.MaxNtfyPriority)
	}
	return ""
}

// notifySecretProblem says which secret has to be entered, "" when none. A
// stored secret belongs to the server it was entered for: another server (of
// any type, selected or not) needs it again.
func (s *server) notifySecretProblem(ctx context.Context, saved settings.NotifyConfig, f *notifyForm) (string, error) {
	for _, sec := range notifySecrets {
		if f.entered[sec.field] != "" {
			continue
		}
		stored, err := s.setFor(ctx).NotifySecret(ctx, sec.field)
		if err != nil {
			return "", err
		}
		switch {
		case stored == "" && sec.required && f.cfg.Target == sec.target:
			return "Please enter the " + sec.label + ".", nil
		case stored != "" && sec.address(f.cfg) != "" && !sameServer(sec.address(saved), sec.address(f.cfg)):
			msg := "Please enter the " + sec.label + " again for the new server"
			if !sec.required {
				msg += ", or clear it first"
			}
			return msg + ".", nil
		}
	}
	return "", nil
}

// postNotifyTypes saves the type switches (POST /settings/notify/types).
// Switching Release on starts the release count (ReleaseSince) now, so no
// release from the time it was off is sent.
func (s *server) postNotifyTypes(w http.ResponseWriter, r *http.Request) {
	if !s.notifyAvailable() {
		http.NotFound(w, r)
		return
	}
	if !parseForm(w, r) {
		return
	}
	ctx := r.Context()
	cfg, err := s.setFor(ctx).NotifyConfig(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	f := r.PostForm
	release := f.Get("release") == "1"
	if release && !cfg.Release {
		cfg.ReleaseSince = s.now()
	}
	cfg.Release, cfg.Import, cfg.Sync, cfg.Backup = release, f.Get("import") == "1", f.Get("sync") == "1", f.Get("backup") == "1"
	cfg.Sequel = f.Get("sequel") == "1"
	if err := s.setFor(ctx).SetNotifyConfig(ctx, cfg); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectNotify(w, r, "The notification types were saved.", "")
}

// postNotifyClear removes one stored secret (POST /settings/notify/clear,
// field=<name>) and changes nothing else.
func (s *server) postNotifyClear(w http.ResponseWriter, r *http.Request) {
	if !s.notifyAvailable() {
		http.NotFound(w, r)
		return
	}
	if !parseForm(w, r) {
		return
	}
	ctx := r.Context()
	target, sec, ok := notifySecretFor(r.PostForm.Get("field"))
	if !ok {
		s.refuseNotify(w, r, "There is no such secret.", nil)
		return
	}
	cfg, err := s.setFor(ctx).NotifyConfig(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := s.setFor(ctx).ClearNotifySecret(ctx, sec.field); err != nil {
		s.internalError(w, r, err)
		return
	}
	notice := "The " + sec.label + " was removed."
	if sec.required && cfg.Target == target {
		notice += " Notifications stop until a new token is saved."
	}
	s.redirectNotify(w, r, notice, "")
}

// postNotifyTest sends one test notification to the saved target at once,
// whatever the switches say (POST /settings/notify/test), and shows the
// result. Target errors carry no secrets.
func (s *server) postNotifyTest(w http.ResponseWriter, r *http.Request) {
	if !s.notifyAvailable() || s.deps.Notifier == nil {
		http.NotFound(w, r)
		return
	}
	cfg, err := s.setFor(r.Context()).NotifyConfig(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if cfg.Target == "" {
		s.redirectNotify(w, r, "", "Choose a notification target and save it first.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	if err := s.deps.Notifier.SendTest(ctx, requestUser(ctx)); err != nil {
		msg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			msg = "the target did not answer in time"
		}
		s.redirectNotify(w, r, "", "The test failed: "+msg)
		return
	}
	s.redirectNotify(w, r, "The test notification was sent.", "")
}

// postNotifySequelCheck starts a sequel check at once (POST
// /settings/notify/sequels/check). A refusal (switch off, no target, a run
// active) is a note on the page; htmx gets the note with 409.
func (s *server) postNotifySequelCheck(w http.ResponseWriter, r *http.Request) {
	sc := s.deps.SequelChecks
	if !s.notifyAvailable() || sc == nil {
		http.NotFound(w, r)
		return
	}
	var note string
	switch err := sc.CheckNow(r.Context(), requestUser(r.Context())); {
	case err == nil:
		s.redirectNotify(w, r, "The sequel check was started.", "")
		return
	case errors.Is(err, notify.ErrSequelRunning):
		note = "A sequel check is already running."
	case errors.Is(err, notify.ErrSequelOff):
		note = "Switch on new sequel alerts and choose a notification target first."
	default:
		s.internalError(w, r, err)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		http.Error(w, note, http.StatusConflict)
		return
	}
	s.redirectNotify(w, r, "", note)
}

// mountNotify registers the routes of Settings > Notifications.
func (s *server) mountNotify(mux *routeMux) {
	mux.HandleFunc("GET /settings/notify", s.getNotify)
	mux.HandleFunc("POST /settings/notify/target", s.postNotifyTarget)
	mux.HandleFunc("POST /settings/notify/types", s.postNotifyTypes)
	mux.HandleFunc("POST /settings/notify/sequels/check", s.postNotifySequelCheck)
	mux.HandleFunc("POST /settings/notify/test", s.postNotifyTest)
	mux.HandleFunc("POST /settings/notify/clear", s.postNotifyClear)
}
