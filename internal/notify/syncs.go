package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/settings"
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

// ItemTitles names a user's items for a digest; false means the item is
// gone or is not the user's.
type ItemTitles interface {
	ItemTitle(ctx context.Context, userID, id int64) (string, bool)
}

// SyncDigestDeps wires a SyncDigest. AfterFunc may be nil.
type SyncDigestDeps struct {
	Titles ItemTitles
	Out    Sink
	// AfterFunc runs f once after d and returns a stop function, like
	// time.AfterFunc(d, f).Stop.
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
}

// SyncDigest collects, per user, the items whose background sync gave up
// for good and sends each user's as one notification an hour after that
// user's first. It is held in memory only: a restart drops a pending digest.
// A nil *SyncDigest ignores everything.
type SyncDigest struct {
	d SyncDigestDeps

	mu      sync.Mutex
	users   map[int64]*userDigest // the pending digests by user
	stopped bool
}

// userDigest is one user's pending digest.
type userDigest struct {
	ids  []int64
	seen map[int64]bool
	stop func() bool // the pending timer
}

// NewSyncDigest returns a digest over d.
func NewSyncDigest(d SyncDigestDeps) *SyncDigest {
	if d.AfterFunc == nil {
		d.AfterFunc = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	return &SyncDigest{d: d, users: map[int64]*userDigest{}}
}

// Failed records that user userID's item id's sync gave up. The user's
// first one after a digest starts the user's hour; an item is listed once
// per digest. A give-up without a user is ignored.
func (s *SyncDigest) Failed(userID, id int64) {
	if s == nil || userID <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	u := s.users[userID]
	if u == nil {
		u = &userDigest{seen: map[int64]bool{}}
		s.users[userID] = u
		u.stop = s.d.AfterFunc(syncWindow, func() { s.flush(userID) })
	}
	if !u.seen[id] {
		u.seen[id] = true
		u.ids = append(u.ids, id)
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
	for _, u := range s.users {
		u.stop()
	}
	s.users = map[int64]*userDigest{}
}

// flush sends user userID's collected items as one notification to that
// user, titled as they are now in the user's library.
func (s *SyncDigest) flush(userID int64) {
	s.mu.Lock()
	var ids []int64
	if u := s.users[userID]; u != nil {
		ids = u.ids
		delete(s.users, userID)
	}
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
		title, ok := s.d.Titles.ItemTitle(ctx, userID, id)
		if !ok || title == "" {
			title = fmt.Sprintf("item %d", id)
		}
		b.WriteByte('\n')
		b.WriteString(title)
	}
	s.d.Out.Notify(Event{UserID: userID, Type: Sync, Title: "Background sync failed", Message: b.String()})
}

// TitlePlugins finds a plugin's manifest (plugin.Registry).
type TitlePlugins interface {
	Manifest(id string) (plugin.Manifest, bool)
}

// LibraryTitles names a user's items as the pages do: in the user's chosen
// title language for the plugin, else its first declared one, with the
// kind's fallbacks.
type LibraryTitles struct {
	Library  *library.Store
	Settings *settings.Store
	Plugins  TitlePlugins
}

// ItemTitle returns user userID's item id's title; false when the item is
// gone, is another user's or cannot be read.
func (t LibraryTitles) ItemTitle(ctx context.Context, userID, id int64) (string, bool) {
	if userID <= 0 {
		return "", false
	}
	item, err := t.Library.For(userID).Item(ctx, id)
	if err != nil || item == nil {
		return "", false
	}
	var fallback []string
	lang := t.Settings.For(userID).TitleLang(ctx, item.PluginID)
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
