package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/allister/allister/internal/appearance"
)

var hexColor = regexp.MustCompile(`^#[0-9a-f]{6}$`)

type manifestIcon struct {
	Src, Sizes, Type, Purpose string
}

type manifestDoc struct {
	Name, ShortName, Display, StartURL, ThemeColor, BackgroundColor string
	Icons                                                           []manifestIcon
}

func (e *env) manifest(t *testing.T) manifestDoc {
	t.Helper()
	rec := e.get("/manifest.webmanifest")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	var m manifestDoc
	str := func(key string, dst *string) {
		if err := json.Unmarshal(raw[key], dst); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	str("name", &m.Name)
	str("short_name", &m.ShortName)
	str("display", &m.Display)
	str("start_url", &m.StartURL)
	str("theme_color", &m.ThemeColor)
	str("background_color", &m.BackgroundColor)
	var icons []map[string]string
	if err := json.Unmarshal(raw["icons"], &icons); err != nil {
		t.Fatal(err)
	}
	for _, i := range icons {
		m.Icons = append(m.Icons, manifestIcon{i["src"], i["sizes"], i["type"], i["purpose"]})
	}
	return m
}

// TestManifestFollowsAppearance: the manifest names the app, opens in a
// standalone window at "/", lists the icons, and takes its theme and
// background colours from the active preset or custom palette.
func TestManifestFollowsAppearance(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.manifest(t)
	if m.Name != "Allister" || m.ShortName == "" || m.Display != "standalone" || m.StartURL != "/" {
		t.Errorf("manifest %+v", m)
	}
	mid, _ := appearance.PresetByID("midnight")
	if m.ThemeColor != mid.Colors["bg"] || m.BackgroundColor != mid.Colors["bg"] {
		t.Errorf("default colours %s/%s, want %s", m.ThemeColor, m.BackgroundColor, mid.Colors["bg"])
	}
	want := map[string]bool{"192x192": false, "512x512": false, "512x512 maskable": false}
	for _, i := range m.Icons {
		if i.Type != "image/png" || !strings.HasPrefix(i.Src, "/icon-") {
			t.Errorf("icon %+v", i)
		}
		key := i.Sizes
		if i.Purpose == "maskable" {
			key += " maskable"
		}
		if _, ok := want[key]; ok {
			want[key] = true
		}
	}
	for k, ok := range want {
		if !ok {
			t.Errorf("no icon %s in %+v", k, m.Icons)
		}
	}
	for _, i := range m.Icons {
		if rec := e.get(i.Src); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
			t.Errorf("%s: %d %q", i.Src, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	// every shipped preset (and the system one): valid colours that are the preset's tokens
	ids := []string{appearance.SystemPreset}
	for _, p := range appearance.Presets {
		ids = append(ids, p.ID)
	}
	for _, id := range ids {
		if err := e.srv.appearances.For(1).SetPreset(ctx, id); err != nil {
			t.Fatal(err)
		}
		res := appearance.Resolve(appearance.Config{Preset: id}, nil)
		m := e.manifest(t)
		for _, c := range []string{m.ThemeColor, m.BackgroundColor} {
			if _, ok := parseHex(c); !ok || !hexColor.MatchString(c) {
				t.Errorf("%s: manifest colour %q is not #rrggbb", id, c)
			}
		}
		if m.ThemeColor != res.Colors["bg"] || m.BackgroundColor != res.Colors["bg"] {
			t.Errorf("%s: manifest %s/%s, want the bg token %s", id, m.ThemeColor, m.BackgroundColor, res.Colors["bg"])
		}
		// the icons are drawn from the accent tokens, which must parse
		for _, tok := range []string{"accent", "accent-text"} {
			if _, ok := parseHex(res.Colors[tok]); !ok {
				t.Errorf("%s: token %s = %q is not #rrggbb", id, tok, res.Colors[tok])
			}
		}
		// the head carries the theme colour too (the system preset both variants)
		head := e.get("/").Body.String()
		mustContain(t, head, `<meta name="theme-color" content="`+res.Colors["bg"]+`"`)
		if id == appearance.SystemPreset {
			mustContain(t, head, `content="`+res.Light["bg"]+`" media="(prefers-color-scheme: light)"`)
		}
	}
	if err := e.srv.appearances.For(1).SetPreset(ctx, "paper"); err != nil {
		t.Fatal(err)
	}

	pal := appearance.Palette{}
	for k, v := range mid.Colors {
		pal[k] = v
	}
	pal["bg"], pal["accent"] = "#123456", "#aa2200"
	if err := e.srv.appearances.For(1).SetPalette(ctx, pal); err != nil {
		t.Fatal(err)
	}
	if m := e.manifest(t); m.ThemeColor != "#123456" || m.BackgroundColor != "#123456" {
		t.Errorf("custom: %+v", m)
	}
	// the custom accent paints the icon: the centre of the maskable icon's
	// corner is the accent (full bleed)
	img, err := png.Decode(bytes.NewReader(e.get("/icon-maskable-512.png").Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(img.At(2, 2)).(color.NRGBA); got != (color.NRGBA{0xaa, 0x22, 0x00, 0xff}) {
		t.Errorf("maskable corner %v, want the custom accent", got)
	}
	if svg := e.get("/icon.svg").Body.String(); !strings.Contains(svg, "#aa2200") {
		t.Errorf("icon.svg does not use the accent: %s", svg)
	}
}

// TestIconPNGSizes: each PNG decodes at its size; rounded icons are
// transparent in the corner and accent in the middle, the ribbon is the
// accent text colour.
func TestIconPNGSizes(t *testing.T) {
	e := newEnv(t)
	mid, _ := appearance.PresetByID("midnight")
	acc, txt := mid.Colors["accent"], mid.Colors["accent-text"]
	for path, size := range map[string]int{"/icon-180.png": 180, "/icon-192.png": 192, "/icon-512.png": 512, "/icon-maskable-512.png": 512} {
		rec := e.get(path)
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("%s: %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
		img, err := png.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
			t.Errorf("%s: %v", path, b)
		}
		px := func(x, y int) string {
			c := color.NRGBAModel.Convert(img.At(x*size/96, y*size/96)).(color.NRGBA)
			if c.A == 0 {
				return "clear"
			}
			return strings.ToLower(hexOf(c))
		}
		corner := px(0, 0)
		if (path == "/icon-512.png" || path == "/icon-192.png") && corner != "clear" {
			t.Errorf("%s: corner %s, want transparent", path, corner)
		}
		if (path == "/icon-180.png" || strings.Contains(path, "maskable")) && corner != acc {
			t.Errorf("%s: corner %s, want full-bleed accent %s", path, corner, acc)
		}
		if got := px(40, 24); got != txt { // inside the ribbon, above the A
			t.Errorf("%s: ribbon %s, want %s", path, got, txt)
		}
	}
	if rec := e.get("/icon-100.png"); rec.Code != 404 {
		t.Errorf("unknown size: %d", rec.Code)
	}
}

func (e *env) conditionalGet(target, etag string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func hexOf(c color.NRGBA) string {
	const d = "0123456789abcdef"
	b := []byte{'#', d[c.R>>4], d[c.R&15], d[c.G>>4], d[c.G&15], d[c.B>>4], d[c.B&15]}
	return string(b)
}

// TestFaviconICO: a PNG-in-ICO with two images, 16 and 32 pixels, each a
// decodable PNG of its size.
func TestFaviconICO(t *testing.T) {
	e := newEnv(t)
	rec := e.get("/favicon.ico")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/x-icon" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	b := rec.Body.Bytes()
	if len(b) < 6+2*16 || binary.LittleEndian.Uint16(b[0:]) != 0 || binary.LittleEndian.Uint16(b[2:]) != 1 || binary.LittleEndian.Uint16(b[4:]) != 2 {
		t.Fatalf("header % x", b[:min(len(b), 6)])
	}
	for i, size := range []int{16, 32} {
		d := b[6+16*i:]
		if int(d[0]) != size || int(d[1]) != size {
			t.Errorf("entry %d: %dx%d", i, d[0], d[1])
		}
		n, off := int(binary.LittleEndian.Uint32(d[8:])), int(binary.LittleEndian.Uint32(d[12:]))
		if off+n > len(b) {
			t.Fatalf("entry %d out of range", i)
		}
		img, err := png.Decode(bytes.NewReader(b[off : off+n]))
		if err != nil || img.Bounds().Dx() != size {
			t.Errorf("entry %d: %v %v", i, err, img)
		}
	}
}

// TestIconCaching: the icons carry an ETag keyed on the appearance version
// (304 on a match) and a new one after an appearance change.
func TestIconCaching(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/icon.svg", "/favicon.svg", "/icon-192.png", "/favicon.ico", "/manifest.webmanifest"} {
		rec := e.get(p)
		tag := rec.Header().Get("ETag")
		if rec.Code != 200 || tag == "" || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: %d etag %q cache %q", p, rec.Code, tag, rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", p)
		}
		rec = e.conditionalGet(p, tag)
		if rec.Code != 304 {
			t.Errorf("%s: If-None-Match gave %d", p, rec.Code)
		}
	}
	old := e.get("/icon.svg").Header().Get("ETag")
	if err := e.srv.appearances.For(1).SetPreset(context.Background(), "paper"); err != nil {
		t.Fatal(err)
	}
	if e.get("/icon.svg").Header().Get("ETag") == old {
		t.Error("ETag did not change with the appearance")
	}
}

var (
	iconLink    = regexp.MustCompile(`<link rel="icon" type="image/svg\+xml" href="/favicon\.svg\?v=[0-9a-f]{16}">`)
	icoLink     = regexp.MustCompile(`<link rel="icon" sizes="32x32" href="/favicon\.ico\?v=[0-9a-f]{16}">`)
	touchLink   = regexp.MustCompile(`<link rel="apple-touch-icon" href="/icon-180\.png\?v=[0-9a-f]{16}">`)
	manifestLnk = regexp.MustCompile(`<link rel="manifest" href="/manifest\.webmanifest\?v=[0-9a-f]{16}">`)
)

// TestEveryPageLinksTheIconsAndManifest: every full page (also an error
// page) links the favicons, the touch icon and the manifest, and carries
// the theme-color meta (light and dark variants for the system preset).
// The markup holds no inline script or style.
func TestEveryPageLinksTheIconsAndManifest(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/anime", "/settings", "/settings/appearance", "/people/999"} {
		body := e.get(target).Body.String()
		head := body[:strings.Index(body, "</head>")]
		for name, re := range map[string]*regexp.Regexp{"svg icon": iconLink, "ico": icoLink, "touch icon": touchLink, "manifest": manifestLnk} {
			if len(re.FindAllString(head, -1)) != 1 {
				t.Errorf("%s: want one %s link in the head: %s", target, name, head)
			}
		}
		if n := strings.Count(head, `<meta name="theme-color"`); n != 1 {
			t.Errorf("%s: %d theme-color metas", target, n)
		}
		if strings.Contains(head, "<style") || strings.Contains(head, " style=") || strings.Contains(head, "onload=") {
			t.Errorf("%s: inline style or handler in the head", target)
		}
		for _, tag := range scriptTags(head) {
			if !strings.Contains(tag, " src=") {
				t.Errorf("%s: inline script %s", target, tag)
			}
		}
	}
	mid, _ := appearance.PresetByID("midnight")
	if !strings.Contains(e.get("/settings").Body.String(), `<meta name="theme-color" content="`+mid.Colors["bg"]+`">`) {
		t.Error("midnight: theme-color is not the page background")
	}

	ctx := context.Background()
	if err := e.srv.appearances.For(1).SetPreset(ctx, appearance.SystemPreset); err != nil {
		t.Fatal(err)
	}
	paper, _ := appearance.PresetByID("paper")
	body := e.get("/settings").Body.String()
	if n := strings.Count(body, `<meta name="theme-color"`); n != 2 ||
		!strings.Contains(body, `<meta name="theme-color" content="`+paper.Colors["bg"]+`" media="(prefers-color-scheme: light)">`) ||
		!strings.Contains(body, `<meta name="theme-color" content="`+mid.Colors["bg"]+`" media="(prefers-color-scheme: dark)">`) {
		t.Errorf("system preset wants light and dark theme-color metas: %s", body[:strings.Index(body, "</head>")])
	}
}

// TestSmallIconsDropTheA: below 48 px the logo is the ribbon only; the
// favicon SVG has no cut-out and icon.svg has.
func TestSmallIconsDropTheA(t *testing.T) {
	e := newEnv(t)
	if strings.Contains(e.get("/favicon.svg").Body.String(), "M40 56") {
		t.Error("favicon.svg carries the A")
	}
	if !strings.Contains(e.get("/icon.svg").Body.String(), "M40 56l8-22 8 22M43 49h10") {
		t.Error("icon.svg has no A")
	}
	if got := e.get("/icon.svg").Header().Get("Content-Type"); got != "image/svg+xml" {
		t.Errorf("content type %q", got)
	}
}

// TestIconPathsArePublic: every public icon path answers without any
// special header, and publicPaths is exactly what is mounted.
func TestIconPathsArePublic(t *testing.T) {
	e := newEnv(t)
	want := len(iconAssets) + 1 // the assets and the manifest
	if len(publicPaths) != want {
		t.Errorf("publicPaths lists %d paths, %d are mounted", len(publicPaths), want)
	}
	for _, p := range publicPaths {
		if rec := e.get(p); rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestParseHexRefusesWhatIsNotRRGGBB(t *testing.T) {
	if c, ok := parseHex("#aa2200"); !ok || c != (color.NRGBA{0xaa, 0x22, 0x00, 0xff}) {
		t.Fatalf("%v %v", c, ok)
	}
	for _, bad := range []string{"", "aa2200", "#aa220", "#aa22000", "#gg2200", "red"} {
		if _, ok := parseHex(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// flipStore answers a different preset on every read, as if the setting
// changed between two reads of one request.
type flipStore struct {
	n   int
	ids []string
}

func (f *flipStore) Get(_ context.Context, key string) (string, bool, error) {
	if key != appearance.KeyPreset {
		return "", false, nil
	}
	f.n++
	return f.ids[f.n%len(f.ids)], true, nil
}
func (f *flipStore) Set(context.Context, string, string) error { return nil }

// TestManifestAndIconsUseOneAppearanceSnapshot: even when the setting
// changes between the reads, the version a file is served and cached under
// belongs to the colours it was drawn with.
func TestManifestAndIconsUseOneAppearanceSnapshot(t *testing.T) {
	e := newEnv(t)
	byVersion := map[string]string{} // stylesheet version -> bg of that preset
	for _, id := range []string{"midnight", "paper"} {
		_, v := appearance.NewService(&mapPresetStore{id}, nil).Stylesheet(context.Background())
		byVersion[v] = appearance.Resolve(appearance.Config{Preset: id}, nil).Colors["bg"]
	}
	flip := &flipStore{ids: []string{"midnight", "paper"}}
	e.srv.appearances = appearance.NewServices(func(int64) appearance.Store { return flip }, nil)
	for i := 0; i < 4; i++ {
		e.srv.appearances.For(1).Invalidate()
		rec := e.get("/manifest.webmanifest")
		var doc struct {
			ThemeColor string `json:"theme_color"`
			Icons      []struct{ Src string }
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		v := strings.TrimPrefix(doc.Icons[0].Src[strings.Index(doc.Icons[0].Src, "?v="):], "?v=")
		if want, ok := byVersion[v]; !ok || want != doc.ThemeColor {
			t.Fatalf("round %d: manifest colour %s under version %s (known: %v)", i, doc.ThemeColor, v, byVersion)
		}
		if et := rec.Header().Get("ETag"); et != `"`+v+`"` {
			t.Fatalf("round %d: ETag %s, links carry %s", i, et, v)
		}
	}
}

type mapPresetStore struct{ preset string }

func (m *mapPresetStore) Get(_ context.Context, key string) (string, bool, error) {
	if key == appearance.KeyPreset {
		return m.preset, true, nil
	}
	return "", false, nil
}
func (m *mapPresetStore) Set(context.Context, string, string) error { return nil }

// TestIconCacheKeepsSeveralVersions: users viewing in turn keep their own
// rendered icons (the cache holds several versions, up to its cap).
func TestIconCacheKeepsSeveralVersions(t *testing.T) {
	var c iconCache
	renders := 0
	render := func() []byte { renders++; return []byte{byte(renders)} }
	for round := 0; round < 3; round++ {
		c.get("a", "/x", render)
		c.get("b", "/x", render)
	}
	if renders != 2 {
		t.Fatalf("two versions in turn rendered %d times, want 2", renders)
	}
	for i := 0; i < iconCacheVersions; i++ {
		c.get(fmt.Sprint("v", i), "/x", render)
	}
	if len(c.files) != iconCacheVersions || len(c.order) != iconCacheVersions {
		t.Fatalf("cache holds %d versions (%d ordered), want at most %d", len(c.files), len(c.order), iconCacheVersions)
	}
	if _, ok := c.files["a"]; ok {
		t.Fatal("the oldest version was kept past the cap")
	}
}
