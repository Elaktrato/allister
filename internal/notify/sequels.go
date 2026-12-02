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
	MissingSequels(ctx context.Context, pluginIDs []string) ([]library.MissingSequel, error)
	MarkSequelsNotified(ctx context.Context, keys []library.SequelKey) error
}

// SequelSettings is where the check keeps its state and reads the switch,
// the title language and the adult choice (settings.Store).
type SequelSettings interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
	NotifyConfig(ctx context.Context) (settings.NotifyConfig, error)
	TitleLang(ctx context.Context, id string) string
	HideAdult(ctx context.Context, id string) bool
}

// SequelDeps wires a SequelChecker. Now, Wait and Logf may be nil.
type SequelDeps struct {
	Library  SequelLibrary
	Settings SequelSettings
	Plugins  ReleasePlugins
	Out      Sink
	// Enqueue stores a job (jobs.Queue.Enqueue).
	Enqueue func(ctx context.Context, kind string, payload any) error
	// Pending counts the queued and running sequel_check jobs.
	Pending func(ctx context.Context) (int, error)
	Now     func() time.Time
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

// SequelChecker asks the sources about the chain ends of finished entries
// every seven days and alerts the sequels the library does not have.
type SequelChecker struct {
	d       SequelDeps
	started time.Time // process start: the first run waits ten minutes
	mu      sync.Mutex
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

// Tick completes the active run when its jobs are done, or starts a run
// when one is due (switched on, a target set, no run recorded and ten
// minutes since start, or seven days since the last completed run).
func (c *SequelChecker) Tick(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg, err := c.d.Settings.NotifyConfig(ctx)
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

// CheckNow starts a run at once unless one is active, whatever the
// schedule says. ErrSequelOff when the switch is off or no target is set.
func (c *SequelChecker) CheckNow(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg, err := c.d.Settings.NotifyConfig(ctx)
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

// Status reports the last completed run and whether one is active.
func (c *SequelChecker) Status(ctx context.Context) SequelStatus {
	var s SequelStatus
	var err error
	if s.LastRun, err = c.stamp(ctx, keySequelLast); err != nil {
		c.d.Logf("sequel check: %v", err)
	}
	started, _ := c.stamp(ctx, keySequelStarted)
	s.Running = !started.IsZero()
	s.Asked, s.Found = c.count(ctx, keySequelLastAsk), c.count(ctx, keySequelFound)
	return s
}

func sequelOn(cfg settings.NotifyConfig) bool { return cfg.Sequel && cfg.Target != "" }

// stamp reads a stored time; zero when none is stored or it is unreadable
// (an unreadable value never blocks the schedule).
func (c *SequelChecker) stamp(ctx context.Context, key string) (time.Time, error) {
	v, ok, err := c.d.Settings.Get(ctx, key)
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

func (c *SequelChecker) count(ctx context.Context, key string) int {
	v, _, err := c.d.Settings.Get(ctx, key)
	n, perr := strconv.Atoi(v)
	if err != nil || perr != nil {
		return 0
	}
	return n
}

// enabledPlugins lists the enabled plugins' ids.
func (c *SequelChecker) enabledPlugins() []string {
	var ids []string
	for _, m := range c.d.Plugins.Manifests() {
		if c.d.Plugins.IsEnabled(m.ID) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// start enqueues one job per chain end and then records the run. When
// chain ends exist and none could be enqueued nothing is recorded (an
// error, so the next tick starts again); a failed single job is logged.
func (c *SequelChecker) start(ctx context.Context) error {
	ends, err := c.d.Library.SequelChainEnds(ctx, c.enabledPlugins())
	if err != nil {
		return err
	}
	queued := 0
	var enqErr error
	for _, e := range ends {
		if enqErr = c.d.Enqueue(ctx, jobs.KindSequelCheck, jobs.SequelCheckPayload{ItemID: e.ItemID, PluginID: e.PluginID}); enqErr != nil {
			c.d.Logf("sequel check: enqueue item %d: %v", e.ItemID, enqErr)
			continue
		}
		queued++
	}
	if len(ends) > 0 && queued == 0 {
		return fmt.Errorf("sequel check: no job could be queued: %w", enqErr)
	}
	if err := c.d.Settings.Set(ctx, keySequelAsked, strconv.Itoa(len(ends))); err != nil {
		return err
	}
	return c.d.Settings.Set(ctx, keySequelStarted, c.d.Now().UTC().Format(time.RFC3339Nano))
}

// finishIfDone does the alert step once no job is left, or when the run
// (begun at started) is older than sequelTimeout.
func (c *SequelChecker) finishIfDone(ctx context.Context, started time.Time) error {
	n, err := c.d.Pending(ctx)
	if err != nil {
		return err
	}
	if n > 0 && c.d.Now().Sub(started) <= sequelTimeout {
		return nil
	}
	cfg, err := c.d.Settings.NotifyConfig(ctx)
	if err != nil {
		return err
	}
	if !sequelOn(cfg) {
		// switched off since the run began: nothing is sent or recorded,
		// and the run does not count as completed. Jobs already queued
		// still drain (fill-only requests, harmless).
		return c.d.Settings.Set(ctx, keySequelStarted, "")
	}
	found, err := c.alert(ctx)
	if err != nil {
		return err
	}
	if err := c.d.Settings.Set(ctx, keySequelLastAsk, strconv.Itoa(c.count(ctx, keySequelAsked))); err != nil {
		return err
	}
	if err := c.d.Settings.Set(ctx, keySequelFound, strconv.Itoa(found)); err != nil {
		return err
	}
	if err := c.d.Settings.Set(ctx, keySequelLast, c.d.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return c.d.Settings.Set(ctx, keySequelStarted, "")
}

// alert sends the missing sequels as one notification, recording them when
// handed over, and returns how many were sent. Adult sequels of a plugin
// that hides adult titles and sequels without an enabled plugin are left
// out and not recorded.
func (c *SequelChecker) alert(ctx context.Context) (int, error) {
	enabled := c.enabledPlugins()
	rows, err := c.d.Library.MissingSequels(ctx, enabled)
	if err != nil {
		return 0, err
	}
	manifests := map[string]plugin.Manifest{}
	for _, m := range c.d.Plugins.Manifests() {
		manifests[m.ID] = m
	}
	var lines []string
	var keys []library.SequelKey
	for _, r := range rows {
		m, ok := manifests[r.PluginID]
		if r.PluginID == "" || !ok || !slices.Contains(enabled, r.PluginID) {
			continue
		}
		if r.Adult && c.d.Settings.HideAdult(ctx, r.PluginID) {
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
	title := "New sequel"
	if last.IsZero() {
		title = fmt.Sprintf("%d sequels you don't have yet", len(keys))
		if len(keys) == 1 {
			title = "1 sequel you don't have yet"
		}
	}
	if len(lines) > sequelLines {
		lines = append(lines[:sequelLines], fmt.Sprintf("and %d more", len(lines)-sequelLines))
	}
	// recorded when handed over: a sequel is never alerted twice
	if err := c.d.Library.MarkSequelsNotified(ctx, keys); err != nil {
		return 0, err
	}
	c.d.Out.Notify(Event{Type: Sequel, Title: title, Message: strings.Join(lines, "\n")})
	return len(keys), nil
}

// line is "<from>: sequel <title>" plus, when the relation carries any, the
// target kind's fields as "label: value" in the kind's order.
func (c *SequelChecker) line(ctx context.Context, m plugin.Manifest, r library.MissingSequel) string {
	var k plugin.KindDef
	if i := slices.IndexFunc(m.Kinds, func(k plugin.KindDef) bool { return k.Key == r.Kind }); i >= 0 {
		k = m.Kinds[i]
	}
	lang := c.d.Settings.TitleLang(ctx, m.ID)
	if lang == "" {
		lang = defaultTitleLang(m)
	}
	title := library.ResolveTitle(r.Titles, lang, k.TitleFallback)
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
	}
	return v.Text
}
