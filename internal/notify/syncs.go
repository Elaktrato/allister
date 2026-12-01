package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

const (
	// syncWindow is how long the first give-up waits for others before
	// the digest is sent: at most one sync notification per hour.
	syncWindow = time.Hour
	// syncLines caps the items listed in one digest.
	syncLines = 20
	// titleTimeout bounds the title lookups of one digest.
	titleTimeout = 30 * time.Second
)

// ItemTitles names items for a digest; false means the item is gone.
type ItemTitles interface {
	ItemTitle(ctx context.Context, id int64) (string, bool)
}

// SyncDigestDeps wires a SyncDigest. AfterFunc may be nil.
type SyncDigestDeps struct {
	Titles ItemTitles
	Out    Sink
	// AfterFunc runs f once after d and returns a stop function, like
	// time.AfterFunc(d, f).Stop.
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
}

// SyncDigest collects the items whose background sync gave up for good and
// sends them as one notification an hour after the first. It is held in
// memory only: a restart drops a pending digest. A nil *SyncDigest ignores
// everything.
type SyncDigest struct {
	d SyncDigestDeps

	mu      sync.Mutex
	ids     []int64
	seen    map[int64]bool
	stop    func() bool // the pending timer, nil when none runs
	stopped bool
}

// NewSyncDigest returns a digest over d.
func NewSyncDigest(d SyncDigestDeps) *SyncDigest {
	if d.AfterFunc == nil {
		d.AfterFunc = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	return &SyncDigest{d: d, seen: map[int64]bool{}}
}

// Failed records that item id's sync gave up. The first one after a digest
// starts the hour; an item is listed once per digest.
func (s *SyncDigest) Failed(id int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	if !s.seen[id] {
		s.seen[id] = true
		s.ids = append(s.ids, id)
	}
	if s.stop == nil {
		s.stop = s.d.AfterFunc(syncWindow, s.flush)
	}
}

// Stop drops a pending digest and ignores later give-ups (shutdown).
func (s *SyncDigest) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.ids, s.seen = nil, map[int64]bool{}
}

// flush sends the collected items as one notification, titled as they are
// now.
func (s *SyncDigest) flush() {
	s.mu.Lock()
	ids := s.ids
	s.ids, s.seen, s.stop = nil, map[int64]bool{}, nil
	stopped := s.stopped
	s.mu.Unlock()
	if stopped || len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), titleTimeout)
	defer cancel()
	var b strings.Builder
	if len(ids) == 1 {
		b.WriteString("1 item could not be synced:")
	} else {
		fmt.Fprintf(&b, "%d items could not be synced:", len(ids))
	}
	for i, id := range ids {
		if i == syncLines {
			fmt.Fprintf(&b, "\nand %d more", len(ids)-syncLines)
			break
		}
		title, ok := s.d.Titles.ItemTitle(ctx, id)
		if !ok || title == "" {
			title = fmt.Sprintf("item %d", id)
		}
		b.WriteByte('\n')
		b.WriteString(title)
	}
	s.d.Out.Notify(Event{Type: Sync, Title: "Background sync failed", Message: b.String()})
}

// TitleLibrary loads an item (library.Library).
type TitleLibrary interface {
	Item(ctx context.Context, id int64) (*library.Item, error)
}

// TitleSettings gives a plugin's chosen title language (settings.Store).
type TitleSettings interface {
	TitleLang(ctx context.Context, id string) string
}

// TitlePlugins finds a plugin's manifest (plugin.Registry).
type TitlePlugins interface {
	Manifest(id string) (plugin.Manifest, bool)
}

// LibraryTitles names items as the pages do: in the plugin's chosen title
// language, else its first declared one, with the kind's fallbacks.
type LibraryTitles struct {
	Library  TitleLibrary
	Settings TitleSettings
	Plugins  TitlePlugins
}

// ItemTitle returns item id's title; false when the item is gone or cannot
// be read.
func (t LibraryTitles) ItemTitle(ctx context.Context, id int64) (string, bool) {
	item, err := t.Library.Item(ctx, id)
	if err != nil || item == nil {
		return "", false
	}
	var fallback []string
	lang := t.Settings.TitleLang(ctx, item.PluginID)
	if m, ok := t.Plugins.Manifest(item.PluginID); ok {
		if lang == "" {
			lang = defaultTitleLang(m)
		}
		if k, ok := kindOf(m, item.Kind); ok {
			fallback = k.TitleFallback
		}
	}
	title := library.ResolveTitle(item.Titles, lang, fallback)
	return title, title != ""
}
