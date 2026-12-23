package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/settings"
)

// Sequel check schedule and limits.
const (
	// sequelFirst is the wait after process start before the first run
	// when none was ever completed.
	sequelFirst = 10 * time.Minute
	// sequelEvery is the time between completed runs.
	sequelEvery = 7 * 24 * time.Hour
	// sequelTimeout ends a run whose jobs are still not done (jobs of a
	// plugin disabled meanwhile stay pending): it finishes with what is filled.
	sequelTimeout = 24 * time.Hour
	// sequelTick is how often Run looks at the schedule and the queue.
	sequelTick = time.Minute
	// sequelSpacing separates the run_after of the jobs of one run, so the
	// single worker also gets to jobs queued meanwhile (imports, syncs).
	sequelSpacing = 10 * time.Second
	// sequelLines caps the sequels listed in one notification.
	sequelLines = 20
)

// Settings keys of the sequel check (kept apart from notify.config, which
// the settings forms rewrite as a whole).
const (
	keySequelStarted = "notify.sequel.run_started"
	keySequelAsked   = "notify.sequel.run_asked"
	keySequelLast    = "notify.sequel.last_run"
	keySequelLastAsk = "notify.sequel.last_asked"
	keySequelFound   = "notify.sequel.last_found"
)

// Answers of CheckNow.
var (
	ErrSequelOff     = errors.New("sequel alerts are switched off or no notification target is set")
	ErrSequelRunning = errors.New("a sequel check is already running")
)

// SequelLibrary is what the sequel check reads and records
// (library.Library).
type SequelLibrary interface {
	SequelChainEnds(ctx context.Context, pluginIDs []string) ([]library.ChainEnd, error)
	MissingSequels(ctx context.Context, pluginIDs []string, titleLang func(pluginID string) string) ([]library.MissingSequel, error)
	MarkSequelsNotified(ctx context.Context, keys []library.SequelKey) error
}

// SequelSettings is where the check keeps its state and reads the switch,
// the title language and the adult choice (settings.User).
type SequelSettings interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
	NotifyConfig(ctx context.Context) (settings.NotifyConfig, error)
	TitleLang(ctx context.Context, id string) string
	HideAdult(ctx context.Context, id string) bool
}

// SequelDeps wires a SequelChecker. Now, Wait and Logf may be nil.
type SequelDeps struct {
	// Library and Settings give one user's library and settings
	// (library.Store.For, settings.Store.For); each user's run state is
	// kept in that user's settings.
	Library  func(userID int64) SequelLibrary
	Settings func(userID int64) SequelSettings
	// Users lists the users Tick looks at, in order (library.Store.UserIDs).
	Users   func(ctx context.Context) ([]int64, error)
	Plugins ReleasePlugins
	Out     Sink
	// EnqueueAt stores a job that runs no earlier than at
	// (jobs.Queue.EnqueueAt).
	EnqueueAt func(ctx context.Context, kind string, payload any, at time.Time) error
	// Queued lists the payloads of the pending and running sequel_check
	// jobs of every user, future-dated ones included
	// (jobs.QueuedSequelChecks); each user's run counts its own.
	Queued func(ctx context.Context) ([]jobs.SequelCheckPayload, error)
	Now    func() time.Time
	// Wait pauses Run for d; it fails when ctx ends.
	Wait func(ctx context.Context, d time.Duration) error
	Logf func(string, ...any)
}

// SequelStatus is what Settings > Notifications shows.
type SequelStatus struct {
	LastRun      time.Time // the last completed run; zero before the first
	Asked, Found int       // of the last completed run
	Running      bool
}

// SequelChecker asks the sources about the chain ends of each user's
// finished entries every seven days and alerts the user to the sequels
// their library does not have. Every user has a run of their own.
type SequelChecker struct {
	d       SequelDeps
	started time.Time // process start: the first run waits ten minutes
	mu      sync.Mutex
}

// sequelRun is one user's side of the checker: the user's library and
// settings.
type sequelRun struct {
	*SequelChecker
	userID int64
	lib    SequelLibrary
	st     SequelSettings
}

// forUser is user userID's run; an error without a user.
func (c *SequelChecker) forUser(userID int64) (*sequelRun, error) {
	if userID <= 0 {
		return nil, errNoUserCheck
	}
	return &sequelRun{SequelChecker: c, userID: userID, lib: c.d.Library(userID), st: c.d.Settings(userID)}, nil
}

// NewSequelChecker returns a checker over d.
func NewSequelChecker(d SequelDeps) *SequelChecker {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Wait == nil {
		d.Wait = sleepCtx
	}
	if d.Logf == nil {
		d.Logf = func(string, ...any) {}
	}
	return &SequelChecker{d: d, started: d.Now()}
}

// Run looks at the schedule every minute until ctx ends. A failed look is
// logged and tried again.
func (c *SequelChecker) Run(ctx context.Context) {
	for {
		if c.d.Wait(ctx, sequelTick) != nil {
			return
		}
		if err := c.Tick(ctx); err != nil && ctx.Err() == nil {
			c.d.Logf("sequel check: %v", err)
		}
	}
}

// Tick looks at every user in turn: it completes the user's active run when
// its jobs are done, or starts a run when one is due (switched on, a target
// set, no run recorded and ten minutes since start, or seven days since the
// last completed run). One user's failure does not hold up the others; the
// errors are returned together.
func (c *SequelChecker) Tick(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	users, err := c.d.Users(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, uid := range users {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r, err := c.forUser(uid)
		if err == nil {
			err = r.tick(ctx)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("user %d: %w", uid, err))
		}
	}
	return errors.Join(errs...)
}

// tick is Tick for one user.
func (c *sequelRun) tick(ctx context.Context) error {
	cfg, err := c.st.NotifyConfig(ctx)
	if err != nil {
		return err
	}
	started, err := c.stamp(ctx, keySequelStarted)
	if err != nil {
		return err
	}
	if started.IsZero() {
		last, err := c.stamp(ctx, keySequelLast)
		if err != nil {
			return err
		}
		now := c.d.Now()
		due := last.IsZero() && !now.Before(c.started.Add(sequelFirst)) || !last.IsZero() && !now.Before(last.Add(sequelEvery))
		if !due || !sequelOn(cfg) {
			return nil
		}
		if err := c.start(ctx); err != nil {
			return err
		}
		started = c.d.Now()
	}
	return c.finishIfDone(ctx, started)
}

// CheckNow starts user userID's run at once unless one is active, whatever
// the schedule says. ErrSequelOff when the user's switch is off or no target
// is set.
func (c *SequelChecker) CheckNow(ctx context.Context, userID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.forUser(userID)
	if err != nil {
		return err
	}
	return r.checkNow(ctx)
}

func (c *sequelRun) checkNow(ctx context.Context) error {
	cfg, err := c.st.NotifyConfig(ctx)
	if err != nil {
		return err
	}
	started, err := c.stamp(ctx, keySequelStarted)
	if err != nil {
		return err
	}
	switch {
	case !started.IsZero():
		return ErrSequelRunning
	case !sequelOn(cfg):
		return ErrSequelOff
	}
	return c.start(ctx)
}

// Status reports user userID's last completed run and whether one is
// active; nothing without a user.
func (c *SequelChecker) Status(ctx context.Context, userID int64) SequelStatus {
	var s SequelStatus
	r, err := c.forUser(userID)
	if err != nil {
		return s
	}
	if s.LastRun, err = r.stamp(ctx, keySequelLast); err != nil {
		c.d.Logf("sequel check: user %d: %v", userID, err)
	}
	started, _ := r.stamp(ctx, keySequelStarted)
	s.Running = !started.IsZero()
	s.Asked, s.Found = r.count(ctx, keySequelLastAsk), r.count(ctx, keySequelFound)
	return s
}

func sequelOn(cfg settings.NotifyConfig) bool { return cfg.Sequel && cfg.Target != "" }

// stamp reads a stored time; zero when none is stored or it is unreadable
// (an unreadable value never blocks the schedule).
func (c *sequelRun) stamp(ctx context.Context, key string) (time.Time, error) {
	v, ok, err := c.st.Get(ctx, key)
	if err != nil {
		return time.Time{}, err
	}
	if !ok || v == "" {
		return time.Time{}, nil
	}
	t, perr := time.Parse(time.RFC3339Nano, v)
	if perr != nil {
		c.d.Logf("sequel check: %s: %v", key, perr)
		return time.Time{}, nil
	}
	return t, nil
}

func (c *sequelRun) count(ctx context.Context, key string) int {
	v, _, err := c.st.Get(ctx, key)
	n, perr := strconv.Atoi(v)
	if err != nil || perr != nil {
		return 0
	}
	return n
}

// enabledPlugins lists the ids of the plugins user userID has enabled.
func (c *SequelChecker) enabledPlugins(userID int64) []string {
	var ids []string
	on := c.d.Plugins.For(userID)
	for _, m := range c.d.Plugins.Manifests() {
		if on.IsEnabled(m.ID) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// start enqueues one job per chain end that has none queued yet, each
// sequelSpacing after the one before, and then records the run. When jobs
// were to be queued and none could be, nothing is recorded (an error, so the
// next tick starts again); a failed single job is logged.
func (c *sequelRun) start(ctx context.Context) error {
	ends, err := c.lib.SequelChainEnds(ctx, c.enabledPlugins(c.userID))
	if err != nil {
		return err
	}
	queued, err := c.d.Queued(ctx)
	if err != nil {
		return err
	}
	have := make(map[int64]bool, len(queued))
	for _, p := range queued {
		if p.UserID == c.userID {
			have[p.ItemID] = true
		}
	}
	now := c.d.Now()
	wanted, done := 0, 0
	var enqErr error
	for _, e := range ends {
		if have[e.ItemID] {
			continue // left over from a run that did not get recorded
		}
		wanted++
		at := now.Add(time.Duration(done) * sequelSpacing)
		if enqErr = c.d.EnqueueAt(ctx, jobs.KindSequelCheck, jobs.SequelCheckPayload{UserID: c.userID, ItemID: e.ItemID, PluginID: e.PluginID}, at); enqErr != nil {
			c.d.Logf("sequel check: enqueue item %d: %v", e.ItemID, enqErr)
			continue
		}
		done++
	}
	if wanted > 0 && done == 0 {
		return fmt.Errorf("sequel check: no job could be queued: %w", enqErr)
	}
	if err := c.st.Set(ctx, keySequelAsked, strconv.Itoa(len(ends))); err != nil {
		return err
	}
	return c.st.Set(ctx, keySequelStarted, c.d.Now().UTC().Format(time.RFC3339Nano))
}

// pending counts the user's queued and running jobs of the plugins the user
// has enabled (a disabled plugin's jobs are held by the queue and do not
// block the run; another user's jobs belong to that user's run).
func (c *sequelRun) pending(ctx context.Context) (int, error) {
	queued, err := c.d.Queued(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	on := c.d.Plugins.For(c.userID)
	for _, p := range queued {
		if p.UserID == c.userID && on.IsEnabled(p.PluginID) {
			n++
		}
	}
	return n, nil
}

// finishIfDone does the alert step once no job is left, or when the run
// (begun at started) is older than sequelTimeout.
func (c *sequelRun) finishIfDone(ctx context.Context, started time.Time) error {
	n, err := c.pending(ctx)
	if err != nil {
		return err
	}
	if n > 0 && c.d.Now().Sub(started) <= sequelTimeout {
		return nil
	}
	cfg, err := c.st.NotifyConfig(ctx)
	if err != nil {
		return err
	}
	if !sequelOn(cfg) {
		// switched off since the run began: nothing is sent or recorded,
		// and the run does not count as completed. Jobs already queued
		// still drain (fill-only requests, harmless).
		return c.st.Set(ctx, keySequelStarted, "")
	}
	found, err := c.alert(ctx)
	if err != nil {
		return err
	}
	if err := c.st.Set(ctx, keySequelLastAsk, strconv.Itoa(c.count(ctx, keySequelAsked))); err != nil {
		return err
	}
	if err := c.st.Set(ctx, keySequelFound, strconv.Itoa(found)); err != nil {
		return err
	}
	if err := c.st.Set(ctx, keySequelLast, c.d.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return c.st.Set(ctx, keySequelStarted, "")
}

// alert sends the missing sequels as one notification, recording them when
// handed over, and returns how many were sent. Adult sequels of a plugin
// that hides adult titles and sequels without an enabled plugin are left
// out and not recorded.
func (c *sequelRun) alert(ctx context.Context) (int, error) {
	enabled := c.enabledPlugins(c.userID)
	manifests := map[string]plugin.Manifest{}
	for _, m := range c.d.Plugins.Manifests() {
		manifests[m.ID] = m
	}
	rows, err := c.lib.MissingSequels(ctx, enabled, func(id string) string { return c.titleLang(ctx, manifests[id]) })
	if err != nil {
		return 0, err
	}
	var lines []string
	var keys []library.SequelKey
	for _, r := range rows {
		m, ok := manifests[r.PluginID]
		if r.PluginID == "" || !ok || !slices.Contains(enabled, r.PluginID) {
			continue
		}
		if r.Adult && c.st.HideAdult(ctx, r.PluginID) {
			continue
		}
		lines = append(lines, c.line(ctx, m, r))
		keys = append(keys, r.Key())
	}
	if len(keys) == 0 {
		return 0, nil
	}
	last, err := c.stamp(ctx, keySequelLast)
	if err != nil {
		return 0, err
	}
	var title string
	switch {
	case last.IsZero() && len(keys) == 1:
		title = "1 sequel you don't have yet"
	case last.IsZero():
		title = fmt.Sprintf("%d sequels you don't have yet", len(keys))
	case len(keys) == 1:
		title = "New sequel"
	default:
		title = fmt.Sprintf("%d new sequels", len(keys))
	}
	if len(lines) > sequelLines {
		lines = append(lines[:sequelLines], fmt.Sprintf("and %d more", len(lines)-sequelLines))
	}
	// recorded when handed over: a sequel is never alerted twice
	if err := c.lib.MarkSequelsNotified(ctx, keys); err != nil {
		return 0, err
	}
	c.d.Out.Notify(Event{UserID: c.userID, Type: Sequel, Title: title, Message: strings.Join(lines, "\n")})
	return len(keys), nil
}

// titleLang is the title language of plugin m: the user's choice, else the
// manifest's first title language.
func (c *sequelRun) titleLang(ctx context.Context, m plugin.Manifest) string {
	if lang := c.st.TitleLang(ctx, m.ID); lang != "" {
		return lang
	}
	return defaultTitleLang(m)
}

// line is "<from>: sequel <title>" plus, when the relation carries any, the
// target kind's fields as "label: value" in the kind's order.
func (c *sequelRun) line(ctx context.Context, m plugin.Manifest, r library.MissingSequel) string {
	var k plugin.KindDef
	if i := slices.IndexFunc(m.Kinds, func(k plugin.KindDef) bool { return k.Key == r.Kind }); i >= 0 {
		k = m.Kinds[i]
	}
	title := library.ResolveTitle(r.Titles, c.titleLang(ctx, m), k.TitleFallback)
	if title == "" {
		title = "(untitled)"
	}
	from := r.FromTitle
	if from == "" {
		from = "(untitled)"
	}
	var pairs []string
	for _, fd := range k.Fields {
		if fd.Key == "type" || fd.Key == k.AdultField {
			continue
		}
		if v, ok := r.Fields[fd.Key]; ok {
			if text := sequelFieldText(fd, v); text != "" {
				pairs = append(pairs, fd.Label+": "+text)
			}
		}
	}
	s := from + ": sequel " + title
	if len(pairs) > 0 {
		s += " — " + strings.Join(pairs, ", ")
	}
	return s
}

// sequelFieldText is a field value as a short text by its type.
func sequelFieldText(fd plugin.FieldDef, v plugin.FieldValue) string {
	switch fd.Type {
	case plugin.FieldNumber:
		if v.Num == nil {
			return ""
		}
		s := strconv.FormatFloat(*v.Num, 'f', -1, 64)
		if fd.Unit != "" {
			s += " " + fd.Unit
		}
		return s
	case plugin.FieldDate:
		if v.Date == nil {
			return ""
		}
		return v.Date.Format("2006-01-02")
	case plugin.FieldList:
		return strings.Join(v.List, ", ")
	default:
		// text, enum and URL values are their text, below
	}
	return v.Text
}
