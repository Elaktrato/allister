package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/settings"
)

// replaceEnv is the library a replace overwrites: books A and B in the list,
// a custom list, a series, an alias, General and other settings.
func replaceEnv(t *testing.T) *appearanceEnv {
	t.Helper()
	e := newAppearanceEnv(t)
	a := e.book("A", "", &library.Entry{Status: library.Active, Notes: "mine"})
	b := e.book("B", e.saveCover(1), &library.Entry{Status: library.Planned})
	c := e.book("Bx", "", &library.Entry{Status: library.Planned})
	if err := e.lib.MergeItems(bg, b, c, nil); err != nil {
		t.Fatal(err)
	}
	l, err := e.lib.CreateList(bg, "Shelf")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.AddToCustomList(bg, l.ID, a); err != nil {
		t.Fatal(err)
	}
	e.seriesOf("Old saga", a, b)
	for k, v := range map[string]string{"source.books.key": "secret", "plugin.book.title_lang": "en"} {
		if err := e.set.Set(bg, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.set.SetTimeZone(bg, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := e.set.SetListPaging(bg, "scroll"); err != nil {
		t.Fatal(err)
	}
	if err := e.app.SetPreset(bg, "forest"); err != nil {
		t.Fatal(err)
	}
	return e
}

// replaceSource is a backup with book C only (in a list and a series), the
// time zone Asia/Tokyo, list paging "pages" and an appearance preset.
func replaceSource(t *testing.T) []byte {
	t.Helper()
	s := newAppearanceEnv(t)
	c := s.book("C", s.saveCover(7), &library.Entry{Status: library.Completed, Notes: "theirs"})
	l, err := s.lib.CreateList(bg, "Reading")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.lib.AddToCustomList(bg, l.ID, c); err != nil {
		t.Fatal(err)
	}
	s.seriesOf("New saga", c)
	if err := s.app.SetPreset(bg, "rose"); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := Write(bg, &b, s.lib, nil, s.covers, s.app, Settings{TimeZone: "Asia/Tokyo", ListPaging: "pages"}, clock); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (e *appearanceEnv) replace(data []byte, enq func(int64, string)) (*Report, error) {
	opts := Options{Library: e.lib, CoversDir: e.covers, Appearance: e.app, TimeZone: e.set, ListPaging: e.set, Replace: true}
	if enq != nil {
		opts.Enqueue = func(_ context.Context, id int64, pluginID string) { enq(id, pluginID) }
	}
	return Restore(bg, bytes.NewReader(data), int64(len(data)), opts)
}

// snapshot is the library as a backup sees it (fixed clock), plus the
// settings table and the cover files.
func (e *appearanceEnv) snapshot() string {
	e.t.Helper()
	var b bytes.Buffer
	if err := Write(bg, &b, e.lib, nil, e.covers, nil, Settings{}, clock); err != nil {
		e.t.Fatal(err)
	}
	_, files := open(e.t, b.Bytes())
	settings := e.tableRows(`SELECT key || '=' || value FROM settings ORDER BY key`)
	return string(files["backup.json"]) + "\n" + strings.Join(settings, "\n") + "\n" + strings.Join(e.files(), "\n")
}

func TestReplaceRestoresExactly(t *testing.T) {
	data := replaceSource(t)
	e := replaceEnv(t)
	filesBefore := e.files()
	var queued []int64
	rep, err := e.replace(data, func(id int64, _ string) { queued = append(queued, id) })
	if err != nil {
		t.Fatal(err)
	}
	if rep.Aborted != "" || rep.Created != 1 || rep.Lists != 1 || rep.SeriesCreated != 1 {
		t.Fatalf("report = %+v", rep)
	}
	var ids []string
	if err := e.lib.BackupItems(bg, 200, func(bi library.BackupItem) error {
		ids = append(ids, bi.SourceID)
		if bi.Entry == nil || bi.Entry.Notes != "theirs" {
			t.Errorf("entry = %+v", bi.Entry)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids, []string{"C"}) {
		t.Errorf("items = %v", ids)
	}
	if got := e.tableRows(`SELECT name FROM lists ORDER BY name`); !reflect.DeepEqual(got, []string{"Reading"}) {
		t.Errorf("lists = %v", got)
	}
	if got := e.seriesTitles(); !reflect.DeepEqual(got, []string{"New saga:C"}) {
		t.Errorf("series = %v", got)
	}
	if got := e.tableRows(aliasRowsQuery); len(got) != 0 {
		t.Errorf("aliases = %v", got)
	}
	// kept: source credentials, plugin settings, appearance
	if e.get("source.books.key") != "secret" || e.get("plugin.book.title_lang") != "en" {
		t.Errorf("settings changed: %v", e.tableRows(`SELECT key || '=' || value FROM settings ORDER BY key`))
	}
	if c, err := e.app.StoredConfig(bg); err != nil || c.Preset != "forest" {
		t.Errorf("appearance = %+v, %v", c, err)
	}
	// the General settings the backup carries take its values
	if z, _ := e.set.StoredTimeZone(bg); z != "Asia/Tokyo" {
		t.Errorf("time zone = %q", z)
	}
	if p, _ := e.set.StoredListPaging(bg); p != "pages" {
		t.Errorf("list paging = %q", p)
	}
	// images of the replaced library stay on disk
	after := e.files()
	for _, f := range filesBefore {
		if !contains(after, f) {
			t.Errorf("%s was removed", f)
		}
	}
	// created items are queued after the commit
	if len(queued) != 1 {
		t.Errorf("queued = %v", queued)
	}
}

func TestReplaceKeepsGeneralSettingsTheBackupDoesNotCarry(t *testing.T) {
	e := replaceEnv(t)
	data := zipOf(t, entry{name: "backup.json", body: jsonOf(t, bookItem("Z"))})
	if _, err := e.replace(data, nil); err != nil {
		t.Fatal(err)
	}
	if z, _ := e.set.StoredTimeZone(bg); z != "Europe/Berlin" {
		t.Errorf("time zone = %q", z)
	}
	if n := itemCount(t, e.env); n != 1 {
		t.Errorf("items = %d", n)
	}
}

func TestReplaceRefusesBadArchiveUnchanged(t *testing.T) {
	good1, _ := json.Marshal(bookItem("1"))
	good2, _ := json.Marshal(bookItem("2"))
	unknown, _ := json.Marshal(library.BackupItem{PluginID: "nope", Kind: "x", Source: "s", SourceID: "1"})
	bad := bookItem("3")
	bad.Titles = nil
	invalid, _ := json.Marshal(bad)
	zipped := func(body string) []byte { return zipOf(t, entry{name: "backup.json", body: []byte(body)}) }
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"corrupt zip", []byte("PK\x03\x04 this is no zip at all"), "not a zip archive"},
		{"format 10", zipped(header("10") + string(good1) + "]}"), "format version 10"},
		{"no backup.json", zipOf(t, entry{name: "other.json", body: []byte("{}")}), "no backup.json"},
		{"damaged after items", zipped(header("2") + string(good1) + `,{"plugin_id": "book", "kind": ,` + string(good2) + "]}"), "damaged"},
		{"truncated", zipped(header("2") + string(good1) + "," + string(good2[:len(good2)/2])), "damaged"},
		{"trailing garbage", zipped(header("2") + string(good1) + "]} trailing"), "after the end"},
		{"series damaged", zipped(header("2") + string(good1) + `],"series":[{"uid":` + "}"), "damaged"},
		{"invalid item", zipped(header("2") + string(good1) + "," + string(invalid) + "]}"), "cannot be restored"},
		{"unknown plugin", zipped(header("2") + string(good1) + "," + string(unknown) + "]}"), "cannot be restored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := replaceEnv(t)
			before := e.snapshot()
			queued := 0
			rep, err := e.replace(tc.data, func(int64, string) { queued++ })
			var rej *RejectError
			if !errors.As(err, &rej) || !strings.Contains(rej.Msg, tc.want) {
				t.Fatalf("err = %v (report %+v), want a refusal mentioning %q", err, rep, tc.want)
			}
			if !strings.Contains(rej.Msg, "Nothing was changed") {
				t.Errorf("message %q does not say nothing changed", rej.Msg)
			}
			if after := e.snapshot(); after != before {
				t.Errorf("library changed:\n%s\n---\n%s", before, after)
			}
			if queued != 0 {
				t.Errorf("queued %d syncs", queued)
			}
		})
	}
}

// A failure after the wipe (here: covers cannot be stored) rolls the whole
// replace back.
func TestReplaceFailureAfterTheWipeRollsBack(t *testing.T) {
	data := replaceSource(t)
	e := replaceEnv(t)
	before := e.snapshot()
	blocked := filepath.Join(e.root, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Restore(bg, bytes.NewReader(data), int64(len(data)), Options{Library: e.lib, CoversDir: filepath.Join(blocked, "covers"), TimeZone: e.set, ListPaging: e.set, Replace: true})
	if err == nil {
		t.Fatal("replace succeeded")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if after := e.snapshot(); after != before {
		t.Errorf("library changed:\n%s\n---\n%s", before, after)
	}
}

func TestReplaceStopsOnCancelUnchanged(t *testing.T) {
	data := replaceSource(t)
	e := replaceEnv(t)
	before := e.snapshot()
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := Restore(ctx, bytes.NewReader(data), int64(len(data)), Options{Library: e.lib, CoversDir: e.covers, Replace: true}); err == nil {
		t.Fatal("replace succeeded")
	}
	if after := e.snapshot(); after != before {
		t.Errorf("library changed")
	}
}

// TestBackupExcludesAccess: a backup of a password-mode instance carries no
// access setting, user, session or password, and a replace restore leaves the
// target's mode, password, sessions and calendar token alone.
func TestBackupExcludesAccess(t *testing.T) {
	src := newAppearanceEnv(t)
	srcAuth := auth.NewStore(src.db, settings.New(src.db), func(id int64) auth.SettingsStore { return settings.New(src.db).For(id) }, func() time.Time { return clock })
	if err := srcAuth.EnablePassword(bg, "source password"); err != nil {
		t.Fatal(err)
	}
	srcTok, _ := srcAuth.CalendarToken(bg, auth.OwnerID)
	sess, err := srcAuth.CreateSession(bg, 1, "source browser")
	if err != nil {
		t.Fatal(err)
	}
	data := src.archive()
	_, files := open(t, data)
	var all string
	for name, b := range files {
		all += name + "\n" + string(b) + "\n"
	}
	for _, secret := range []string{"access", srcTok, sess, "source password", "pbkdf2", "password_hash"} {
		if secret != "" && strings.Contains(all, secret) {
			t.Errorf("backup contains %q", secret)
		}
	}

	dst := replaceEnv(t) // open instance with its own state
	dstAuth := auth.NewStore(dst.db, settings.New(dst.db), func(id int64) auth.SettingsStore { return settings.New(dst.db).For(id) }, func() time.Time { return clock })
	if err := dstAuth.EnablePassword(bg, "target password"); err != nil {
		t.Fatal(err)
	}
	dstTok, _ := dstAuth.CalendarToken(bg, auth.OwnerID)
	dstSess, _ := dstAuth.CreateSession(bg, 1, "target browser")
	for _, replace := range []bool{false, true} {
		opts := Options{Library: dst.lib, CoversDir: dst.covers, Appearance: dst.app, TimeZone: dst.set, ListPaging: dst.set, Replace: replace}
		if _, err := Restore(bg, bytes.NewReader(data), int64(len(data)), opts); err != nil {
			t.Fatal(err)
		}
		if m, _ := dstAuth.Mode(bg); m != auth.ModePassword {
			t.Errorf("replace=%v: mode = %q", replace, m)
		}
		if !dstAuth.Check(bg, "target password") || dstAuth.Check(bg, "source password") {
			t.Errorf("replace=%v: password changed", replace)
		}
		if tok, _ := dstAuth.CalendarToken(bg, auth.OwnerID); tok != dstTok {
			t.Errorf("replace=%v: calendar token changed", replace)
		}
		if _, ok, _ := dstAuth.Session(bg, dstSess); !ok {
			t.Errorf("replace=%v: session lost", replace)
		}
	}
}
