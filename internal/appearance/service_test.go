package appearance

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mapStore is an in-memory settings store.
type mapStore struct {
	m    map[string]string
	fail error
}

func (s *mapStore) Get(_ context.Context, k string) (string, bool, error) {
	if s.fail != nil {
		return "", false, s.fail
	}
	v, ok := s.m[k]
	return v, ok, nil
}

func (s *mapStore) Set(_ context.Context, k, v string) error {
	if s.fail != nil {
		return s.fail
	}
	s.m[k] = v
	return nil
}

func TestServiceDefaultsAndCache(t *testing.T) {
	ctx := context.Background()
	st := &mapStore{m: map[string]string{}}
	s := NewService(st, nil)
	css, v := s.Stylesheet(ctx)
	if string(css) != string(CSS(Config{}, nil)) || len(v) != 16 {
		t.Fatalf("default stylesheet %q version %q", css, v)
	}
	// cached: a change behind the service's back is not seen until Invalidate
	st.m[KeyPreset] = "paper"
	if _, v2 := s.Stylesheet(ctx); v2 != v {
		t.Fatal("not cached")
	}
	s.Invalidate()
	if _, v2 := s.Stylesheet(ctx); v2 == v {
		t.Fatal("Invalidate kept the old stylesheet")
	}
}

func TestServiceSettersValidateAndInvalidate(t *testing.T) {
	ctx := context.Background()
	st := &mapStore{m: map[string]string{}}
	s := NewService(st, nil)
	_, v0 := s.Stylesheet(ctx)

	if err := s.SetPreset(ctx, "forest"); err != nil {
		t.Fatal(err)
	}
	_, v1 := s.Stylesheet(ctx)
	if v1 == v0 || st.m[KeyPreset] != "forest" || st.m[KeyPalette] != "" {
		t.Fatalf("preset: %v %q", st.m, v1)
	}
	m := full()
	m["accent"] = "#123456"
	if err := s.SetPalette(ctx, m); err != nil {
		t.Fatal(err)
	}
	css, _ := s.Stylesheet(ctx)
	if !strings.Contains(string(css), "--al-accent: 18 52 86;") || !strings.HasPrefix(st.m[KeyPalette], "{") {
		t.Fatalf("palette not applied: %s", st.m[KeyPalette])
	}
	// choosing a preset again drops the edited palette
	if err := s.SetPreset(ctx, "forest"); err != nil || st.m[KeyPalette] != "" {
		t.Fatalf("preset kept the palette: %v", err)
	}
	if err := s.SetPalette(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetPalette(ctx); err != nil || st.m[KeyPalette] != "" {
		t.Fatal("reset")
	}
	if err := s.SetFont(ctx, "system-serif"); err != nil || st.m[KeyFont] != "system-serif" {
		t.Fatal("font")
	}
	if err := s.SetScale(ctx, "large"); err != nil || st.m[KeyScale] != "large" {
		t.Fatal("scale")
	}

	before := len(st.m)
	for name, err := range map[string]error{
		"preset":  s.SetPreset(ctx, "nope"),
		"preset2": s.SetPreset(ctx, "midnight;}"),
		"palette": s.SetPalette(ctx, Palette{"bg": "red"}),
		"font":    s.SetFont(ctx, "comic-sans"),
		"upload":  s.SetFont(ctx, "upload-1"),
		"scale":   s.SetScale(ctx, "huge"),
	} {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if len(st.m) != before || st.m[KeyFont] != "system-serif" {
		t.Errorf("a refused value was stored: %v", st.m)
	}
}

// TestServiceInvalidStoredValuesFallBack: whatever the database holds, the
// stylesheet renders with the defaults for the broken values.
func TestServiceInvalidStoredValuesFallBack(t *testing.T) {
	ctx := context.Background()
	st := &mapStore{m: map[string]string{
		KeyPreset: "gone", KeyPalette: `{"bg":"red;}"}`, KeyFont: "x;}", KeyScale: "</style>",
	}}
	css, _ := NewService(st, nil).Stylesheet(ctx)
	if string(css) != string(CSS(Config{}, nil)) {
		t.Errorf("broken settings did not fall back to the defaults:\n%s", css)
	}
	st.m[KeyPalette] = "not json"
	if c := NewService(st, nil).Config(ctx); c.Palette != nil {
		t.Error("a broken palette was returned")
	}
	// a failing store serves the defaults and refuses writes
	bad := &mapStore{fail: errors.New("disk")}
	s := NewService(bad, nil)
	if css, _ := s.Stylesheet(ctx); string(css) != string(CSS(Config{}, nil)) {
		t.Error("read error did not serve the defaults")
	}
	if err := s.SetPreset(ctx, "paper"); err == nil {
		t.Error("write error swallowed")
	}
	if css, _ := NewService(nil, nil).Stylesheet(ctx); string(css) != string(CSS(Config{}, nil)) {
		t.Error("nil store")
	}
	if err := NewService(nil, nil).SetScale(ctx, "large"); err == nil {
		t.Error("nil store accepted a write")
	}
}

// TestServiceDoesNotCacheAfterAReadError: a stylesheet rendered while the
// settings could not be read (defaults) is served but not kept, so the
// next request sees the real settings without waiting for a change.
func TestServiceDoesNotCacheAfterAReadError(t *testing.T) {
	ctx := context.Background()
	st := &mapStore{m: map[string]string{KeyPreset: "paper"}, fail: errors.New("database is locked")}
	s := NewService(st, nil)
	css, v := s.Stylesheet(ctx)
	if string(css) != string(CSS(Config{}, nil)) {
		t.Fatal("read error did not serve the defaults")
	}
	st.fail = nil
	css2, v2 := s.Stylesheet(ctx)
	if v2 == v || !strings.Contains(string(css2), "color-scheme: light;") {
		t.Fatal("the defaults rendered during a read error were cached")
	}
	// healthy reads are cached again
	st.m[KeyPreset] = "forest"
	if _, v3 := s.Stylesheet(ctx); v3 != v2 {
		t.Error("a healthy stylesheet was not cached")
	}
}

// TestSnapshotMatchesTheStylesheet: the resolved appearance and the version
// come from one state (also when served from the cache).
func TestSnapshotMatchesTheStylesheet(t *testing.T) {
	ctx := context.Background()
	st := &mapStore{m: map[string]string{KeyPreset: "paper"}}
	s := NewService(st, nil)
	for i := 0; i < 2; i++ { // computed, then cached
		res, v := s.Snapshot(ctx)
		_, want := s.Stylesheet(ctx)
		if res.Preset != "paper" || v != want {
			t.Fatalf("round %d: %q %s, want paper %s", i, res.Preset, v, want)
		}
	}
	st.m[KeyPreset] = "forest"
	s.Invalidate()
	if res, _ := s.Snapshot(ctx); res.Preset != "forest" {
		t.Fatalf("after a change: %q", res.Preset)
	}
}

// TestServicesArePerUser: each user has their own cached service over their
// own settings; user 0 (no user) gets the defaults and changes nothing.
func TestServicesArePerUser(t *testing.T) {
	ctx := context.Background()
	stores := map[int64]*mapStore{1: {m: map[string]string{}}, 2: {m: map[string]string{}}}
	asked := map[int64]int{}
	svcs := NewServices(func(id int64) Store {
		asked[id]++
		if st, ok := stores[id]; ok {
			return st
		}
		return nil
	}, nil)
	def := Resolve(Config{}, nil).Preset
	if err := svcs.For(1).SetPreset(ctx, "sand"); err != nil {
		t.Fatal(err)
	}
	if p := svcs.For(1).Resolved(ctx).Preset; p != "sand" {
		t.Fatalf("user 1's preset %q", p)
	}
	if p := svcs.For(2).Resolved(ctx).Preset; p != def {
		t.Fatalf("user 2 sees %q, want the default %q", p, def)
	}
	_, v2 := svcs.For(2).Stylesheet(ctx)
	if err := svcs.For(1).SetPreset(ctx, "paper"); err != nil {
		t.Fatal(err)
	}
	if _, v := svcs.For(2).Stylesheet(ctx); v != v2 {
		t.Fatalf("user 1's change moved user 2's version %s -> %s", v2, v)
	}
	if _, v1 := svcs.For(1).Stylesheet(ctx); v1 == v2 {
		t.Fatal("user 1 and 2 share a version after different presets")
	}
	if a, b := svcs.For(1), svcs.For(1); a != b || a == svcs.For(2) {
		t.Fatal("For is not cached per user")
	}
	if asked[1] != 1 || asked[2] != 1 {
		t.Fatalf("stores asked %v, want once per user", asked)
	}
	for _, id := range []int64{0, -1} {
		if err := svcs.For(id).SetPreset(ctx, "sand"); err == nil {
			t.Fatalf("user %d changed a setting", id)
		}
		if css, _ := svcs.For(id).Stylesheet(ctx); string(css) != string(CSS(Config{}, nil)) {
			t.Fatalf("user %d's stylesheet is not the defaults'", id)
		}
		if svcs.For(id).Fonts() != nil {
			t.Fatalf("user %d has fonts", id)
		}
	}
	if asked[0] != 0 || asked[-1] != 0 {
		t.Fatalf("a store was asked for no user: %v", asked)
	}
	old := svcs.For(1)
	svcs.Forget(1)
	if n := svcs.For(1); n == old || n.Resolved(ctx).Preset != "paper" {
		t.Fatalf("after Forget: same %v, preset %q", n == old, n.Resolved(ctx).Preset)
	}
	if svcs.Fonts() != nil {
		t.Fatal("Fonts without a font store")
	}
	// no stores at all: the defaults for everyone
	none := NewServices(nil, nil)
	if err := none.For(1).SetPreset(ctx, "sand"); err == nil {
		t.Fatal("a nil stores func stored a setting")
	}
}

// TestServicesFontsArePerUser: each user's service lists only their own
// uploaded fonts; Fonts is the root store.
func TestServicesFontsArePerUser(t *testing.T) {
	u1, d, _ := newFontStore(t)
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES(2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	fs := u1.For(0) // the root: For gives each user's view
	svcs := NewServices(func(int64) Store { return &mapStore{m: map[string]string{}} }, fs)
	if svcs.Fonts() != fs {
		t.Fatal("Fonts is not the root store")
	}
	ctx := context.Background()
	if _, _, err := svcs.For(2).AddFont(ctx, "Theirs", bytes.NewReader(woff2File(t))); err != nil {
		t.Fatal(err)
	}
	if n := len(svcs.For(1).Uploads(ctx)); n != 0 {
		t.Fatalf("user 1 lists %d of user 2's fonts", n)
	}
	if n := len(svcs.For(2).Uploads(ctx)); n != 1 {
		t.Fatalf("user 2 lists %d fonts", n)
	}
}

// TestDeleteFontClearsTheAppFontFirst: the app font setting goes back to the
// default before the font is deleted, so a deletion that fails after its row
// is gone (here the file cannot be removed) leaves no setting naming the
// deleted id, which the next upload would take over (ids are reused).
func TestDeleteFontClearsTheAppFontFirst(t *testing.T) {
	fonts, _, dir := newFontStore(t)
	set := &mapStore{m: map[string]string{}}
	svc := NewService(set, fonts)
	ctx := context.Background()
	f, _, err := svc.AddFont(ctx, "Mine", bytes.NewReader(woff2File(t)))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetFont(ctx, uploadedID(f.ID)); err != nil {
		t.Fatal(err)
	}
	// the file turns into a non-empty directory: os.Remove fails
	p := filepath.Join(dir, f.File)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteFont(ctx, f.ID); err == nil {
		t.Fatal("the delete reported no error")
	}
	if got := set.m[KeyFont]; got != "" {
		t.Fatalf("app font = %q after the delete, want the default", got)
	}
	g, _, err := svc.AddFont(ctx, "Next", bytes.NewReader(fakeFont("OTTO", 128)))
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Resolved(ctx).Font.ID; got == uploadedID(g.ID) {
		t.Fatalf("the next upload (id %d) became the app font", g.ID)
	}
}
