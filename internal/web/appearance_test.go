package web

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
)

// stylesheetLink returns the version of the /appearance.css link of a full
// page, failing when there is none or more than one.
func stylesheetLink(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`<link rel="stylesheet" href="/appearance\.css\?v=([0-9a-f]{16})">`).FindAllStringSubmatch(body, -1)
	if len(m) != 1 {
		t.Fatalf("want one versioned /appearance.css link, found %d in %s", len(m), body)
	}
	return m[0][1]
}

// TestAppearanceStylesheetServed: /appearance.css answers the generated CSS
// as text/css with nosniff; the current version is cached immutably, any
// other (or none) must be revalidated.
func TestAppearanceStylesheetServed(t *testing.T) {
	e := newEnv(t)
	css, v := e.srv.appearances.For(1).Stylesheet(context.Background())
	rec := e.get("/appearance.css?v=" + v)
	if rec.Code != 200 || rec.Body.String() != string(css) {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	h := rec.Header()
	if h.Get("Content-Type") != "text/css; charset=utf-8" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers %v", h)
	}
	if h.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("current version: Cache-Control %q", h.Get("Cache-Control"))
	}
	for _, target := range []string{"/appearance.css", "/appearance.css?v=0000000000000000", "/appearance.css?v=" + v + "x"} {
		rec := e.get(target)
		if rec.Code != 200 || rec.Body.String() != string(css) || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q", target, rec.Code, rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", target)
		}
	}
	if rec := e.do("POST", "/appearance.css", nil, false); rec.Code != 405 {
		t.Errorf("POST: %d", rec.Code)
	}
}

// TestEveryPageLinksTheVersionedStylesheet: every full page (list,
// settings, an error page) links /appearance.css with the current version,
// render-blocking in the head after app.css; a settings change changes the
// version on the next page.
func TestEveryPageLinksTheVersionedStylesheet(t *testing.T) {
	e := newEnv(t)
	_, v := e.srv.appearances.For(1).Stylesheet(context.Background())
	for _, target := range []string{"/anime", "/settings", "/settings/backup", "/settings/plugins", "/people/999"} {
		rec := e.get(target)
		body := rec.Body.String()
		if got := stylesheetLink(t, body); got != v {
			t.Errorf("%s (%d): version %s, want %s", target, rec.Code, got, v)
		}
		head := body[:strings.Index(body, "</head>")]
		if i, j := strings.Index(head, `href="/static/app.css"`), strings.Index(head, `href="/appearance.css`); i < 0 || j < i {
			t.Errorf("%s: /appearance.css must follow app.css in the head", target)
		}
	}
	if rec := e.get("/people/999"); rec.Code != 404 {
		t.Fatalf("error page status %d", rec.Code)
	}
	if err := e.srv.appearances.For(1).SetPreset(context.Background(), "paper"); err != nil {
		t.Fatal(err)
	}
	if got := stylesheetLink(t, e.get("/settings").Body.String()); got == v {
		t.Error("the version did not change after a settings change")
	}
}

// colourClass finds Tailwind colour utilities naming a palette colour.
var colourClass = regexp.MustCompile(`(?:^|[\s"':{}])((?:bg|text|border-[xytrblse]|border|divide|ring-offset|ring|accent|placeholder|from|via|to|outline|decoration|caret|fill|stroke|shadow)-(?:white|black|(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-(?:50|[1-9]00|950)))(?:/\d+)?\b`)

// utilityTheme maps a colour utility prefix to the Tailwind theme key the
// map configures (divide colours follow borderColor).
var utilityTheme = map[string]string{"bg": "backgroundColor", "text": "textColor", "border": "borderColor", "divide": "borderColor", "ring": "ringColor", "accent": "accentColor"}

// TestTemplatesUseOnlyThemedColours: every colour class in a template is
// mapped to a theme token (internal/appearance/tailwind-map.json, read by
// tailwind.config.js), so it follows the appearance settings; an unmapped
// class would generate no CSS at all. No template carries an arbitrary
// colour or an inline style.
func TestTemplatesUseOnlyThemedColours(t *testing.T) {
	m, err := appearance.LoadTailwindMap("../appearance/tailwind-map.json")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	err = fs.WalkDir(templateFS, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := templateFS.ReadFile(path)
		if err != nil {
			return err
		}
		body := string(b)
		for _, sm := range colourClass.FindAllStringSubmatch(body, -1) {
			found++
			class := sm[1]
			var util, colour string
			for p := range utilityTheme {
				if c, ok := strings.CutPrefix(class, p+"-"); ok && (util == "" || len(p) > len(util)) {
					util, colour = p, c
				}
			}
			// side borders (border-l-*, border-x-*, ...) use borderColor too
			if side := regexp.MustCompile(`^border-[xytrblse]-(.+)$`).FindStringSubmatch(class); side != nil {
				util, colour = "border", side[1]
			}
			if util == "" {
				t.Errorf("%s: %s is a colour utility the theme does not map (use bg, text, border, divide, ring or accent)", path, class)
				continue
			}
			if _, ok := m[utilityTheme[util]][colour]; !ok {
				t.Errorf("%s: %s is not mapped to a token in tailwind-map.json (%s)", path, class, utilityTheme[util])
			}
		}
		// input.css gives accent backgrounds their text colour by the exact
		// classes bg-indigo-600 and bg-indigo-500: an accent background
		// set only through a variant (md:bg-indigo-600) would miss it
		for _, v := range accentViolations(body) {
			t.Errorf("%s: %s: an accent background must be the plain class bg-indigo-600 (hover:bg-indigo-500 next to it)", path, v)
		}
		if regexp.MustCompile(`-\[(#|rgb|hsl|color)`).MatchString(body) {
			t.Errorf("%s: arbitrary colour value", path)
		}
		// a strict CSP (no 'unsafe-inline' styles) must stay possible: a
		// bar's width is a w-pct-N class (widthClass), never a style
		for _, st := range regexp.MustCompile(`(?i)\sstyle\s*=`).FindAllString(body, -1) {
			t.Errorf("%s: inline style attribute%s", path, st)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	css, err := staticFS.ReadFile("static/input.css")
	if err != nil {
		t.Fatal(err)
	}
	if lit := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|rgba?\(\s*\d|hsla?\(`).FindAllString(string(css), -1); len(lit) > 0 {
		t.Errorf("input.css names fixed colours %v: use rgb(var(--al-<token>))", lit)
	}
	if found < 100 {
		t.Fatalf("only %d colour classes found: the pattern is broken", found)
	}
	// the pattern catches what it should
	for _, c := range []string{`class="bg-slate-950"`, `class="x hover:text-white"`, `class="from-rose-500"`, `{{if .A}}text-gray-50{{end}}`,
		`class="border-l-red-500"`, `class="border-t-slate-800"`, `class="md:border-x-amber-700"`, `class="border-s-white"`} {
		if !colourClass.MatchString(c) {
			t.Errorf("pattern misses %s", c)
		}
	}
	if v := accentViolations(`<a class="rounded bg-indigo-600 hover:bg-indigo-500">`); len(v) != 0 {
		t.Errorf("a plain accent button is refused: %v", v)
	}
	for _, bad := range []string{`<a class="md:bg-indigo-600">`, `<a class="x hover:bg-indigo-500">`, `<a class="bg-slate-800 focus:bg-indigo-600">`} {
		if len(accentViolations(bad)) == 0 {
			t.Errorf("accent check misses %s", bad)
		}
	}
	for _, c := range []string{`class="text-sm"`, `class="text-[1rem]"`, `class="border-b"`, `class="ring-2"`} {
		if colourClass.MatchString(c) {
			t.Errorf("pattern matches %s", c)
		}
	}
}

// accentViolations lists accent backgrounds of a template given only
// through a variant: input.css re-points text-white on the exact classes
// bg-indigo-600 and bg-indigo-500, so the plain class must be there.
func accentViolations(body string) []string {
	var out []string
	for _, attr := range regexp.MustCompile(`class="[^"]*"`).FindAllString(body, -1) {
		for _, v := range regexp.MustCompile(`[a-z-]+:bg-indigo-(?:500|600)\b`).FindAllString(attr, -1) {
			if v != "hover:bg-indigo-500" || !regexp.MustCompile(`[\s"]bg-indigo-600[\s"]`).MatchString(attr) {
				out = append(out, v)
			}
		}
	}
	return out
}

// presetBg is the background colour of a preset.
func presetBg(id string) string {
	return appearance.Resolve(appearance.Config{Preset: id}, nil).Colors["bg"]
}

// TestAppearanceIsPerUser: in Accounts mode each user sets their own
// appearance; their pages, stylesheet and manifest show their own colours,
// and a request without a session gets the admin's, revalidated and varying
// by cookie, whatever version it names.
func TestAppearanceIsPerUser(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	c2 := inviteUser(t, e, c1, "Second")
	before := userOneDump(t, e.d)
	if rec := e.as(c2, "POST", "/settings/appearance/preset", url.Values{"preset": {"sand"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's preset: %d", rec.Code)
	}
	assertUserOneUnchanged(t, e.d, before, "user 2's appearance change")
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'u.2.appearance.%'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("user 2's appearance rows: %d (%v)", n, err)
	}
	v1 := stylesheetLink(t, e.as(c1, "GET", "/settings", nil).Body.String())
	v2 := stylesheetLink(t, e.as(c2, "GET", "/settings", nil).Body.String())
	if v1 == v2 {
		t.Fatalf("both users link version %s", v1)
	}
	sand, admin := presetBg("sand"), presetBg("")
	if sand == admin {
		t.Fatal("test needs a preset that differs from the default")
	}
	css := func(c *http.Cookie, v string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/appearance.css?v="+v, nil)
		if c != nil {
			r.AddCookie(c)
		}
		return e.serve(r)
	}
	sandCSS, adminCSS := string(appearance.CSS(appearance.Config{Preset: "sand"}, nil)), string(appearance.CSS(appearance.Config{}, nil))
	if rec := css(c2, v2); rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") || rec.Body.String() != sandCSS {
		t.Fatalf("user 2's stylesheet: %d %q sand %v", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String() == sandCSS)
	}
	if rec := css(c1, v1); rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") || rec.Body.String() != adminCSS {
		t.Fatalf("user 1's stylesheet: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	// user 1 asking for user 2's version gets their own, not immutable
	if rec := css(c1, v2); rec.Body.String() != adminCSS || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("user 1 with user 2's version: %q admin's %v", rec.Header().Get("Cache-Control"), rec.Body.String() == adminCSS)
	}
	for _, v := range []string{v2, ""} {
		rec := css(nil, v)
		if rec.Code != 200 || rec.Body.String() != adminCSS || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("anonymous ?v=%s: %d %q admin's %v", v, rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String() == adminCSS)
		}
		if !slices.Contains(rec.Header().Values("Vary"), "Cookie") {
			t.Errorf("anonymous ?v=%s: Vary %v lacks Cookie", v, rec.Header().Values("Vary"))
		}
	}
	manifest := func(c *http.Cookie) (string, string) {
		r := httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil)
		if c != nil {
			r.AddCookie(c)
		}
		rec := e.serve(r)
		var doc struct {
			ThemeColor string `json:"theme_color"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.ThemeColor, rec.Header().Get("ETag")
	}
	if got, etag := manifest(c2); got != sand || etag != `"`+v2+`"` {
		t.Errorf("user 2's manifest: theme %s etag %s, want %s %q", got, etag, sand, v2)
	}
	if got, etag := manifest(c1); got != admin || etag != `"`+v1+`"` {
		t.Errorf("user 1's manifest: theme %s etag %s, want %s %q", got, etag, admin, v1)
	}
	if got, _ := manifest(nil); got != admin {
		t.Errorf("anonymous manifest: theme %s, want the admin's %s", got, admin)
	}
	// an icon follows its viewer too (the ETag is the viewer's version)
	r := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil)
	r.AddCookie(c2)
	sandAccent := appearance.Resolve(appearance.Config{Preset: "sand"}, nil).Colors["accent"]
	if rec := e.serve(r); rec.Header().Get("ETag") != `"`+v2+`"` || !strings.Contains(rec.Body.String(), sandAccent) {
		t.Errorf("user 2's favicon: etag %s", rec.Header().Get("ETag"))
	} else if !slices.Contains(rec.Header().Values("Vary"), "Cookie") {
		t.Errorf("user 2's favicon: Vary %v lacks Cookie", rec.Header().Values("Vary"))
	}
	// user 2's share card file is drawn in user 2's colours (writeShareSVG)
	if got := e.srv.appearanceFor(auth.WithUser(context.Background(), 2)).Resolved(context.Background()).Colors["bg"]; got != sand {
		t.Errorf("appearanceFor(user 2) bg %s", got)
	}
}

// TestLoginPageUsesTheAdminsTheme: the login and invite pages, which have no
// user, link the admin's stylesheet version.
func TestLoginPageUsesTheAdminsTheme(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	if rec := e.as(c1, "POST", "/settings/appearance/preset", url.Values{"preset": {"paper"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("the admin's preset: %d", rec.Code)
	}
	c2 := inviteUser(t, e, c1, "Second")
	if rec := e.as(c2, "POST", "/settings/appearance/preset", url.Values{"preset": {"sand"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's preset: %d", rec.Code)
	}
	admin := stylesheetLink(t, e.as(c1, "GET", "/settings", nil).Body.String())
	if v2 := stylesheetLink(t, e.as(c2, "GET", "/settings", nil).Body.String()); v2 == admin {
		t.Fatal("user 2 links the admin's version")
	}
	tok := e.invite(t, c1)
	for _, target := range []string{"/login", "/invite/" + tok} {
		rec := e.serve(htmlReq(target))
		if rec.Code != 200 {
			t.Fatalf("GET %s: %d", target, rec.Code)
		}
		if got := stylesheetLink(t, rec.Body.String()); got != admin {
			t.Errorf("GET %s links %s, want the admin's %s", target, got, admin)
		}
	}
}

// TestAppearanceForWithoutUserFailsClosed: a request without a user reads
// the defaults and changes nothing, never the admin's appearance; only the
// stylesheet link of a public page names the admin's.
func TestAppearanceForWithoutUserFailsClosed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.srv.appearances.For(1).SetPreset(ctx, "sand"); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{0, -1} {
		uctx := ctx
		if uid != 0 {
			uctx = auth.WithUser(ctx, uid)
		}
		app := e.srv.appearanceFor(uctx)
		if app == e.srv.appearances.For(1) || app.Resolved(uctx).Preset == "sand" {
			t.Fatalf("user %d reads the admin's appearance", uid)
		}
		if err := app.SetPreset(uctx, "paper"); err == nil {
			t.Fatalf("user %d's write was not refused", uid)
		}
		if app.Fonts() != nil {
			t.Fatalf("user %d has fonts", uid)
		}
	}
	if p, _, _ := e.setStore.For(1).Get(ctx, appearance.KeyPreset); p != "sand" {
		t.Fatalf("the admin's preset %q", p)
	}
	_, v := e.srv.appearances.For(1).Snapshot(ctx)
	if link := string(e.srv.appearanceLink(ctx)); !strings.Contains(link, "?v="+v) {
		t.Fatalf("a public page's link %q, want the admin's version %s", link, v)
	}
}

// TestAppearanceStylesheetFallsBackToTheAdmins: a request whose session
// cookie is invalid, expired (the user is gone), stale in Open mode or
// cannot be looked up gets the admin's stylesheet, never a 5xx.
func TestAppearanceStylesheetFallsBackToTheAdmins(t *testing.T) {
	e := newEnv(t)
	if err := e.srv.appearances.For(1).SetPreset(context.Background(), "sand"); err != nil {
		t.Fatal(err)
	}
	adminCSS := string(appearance.CSS(appearance.Config{Preset: "sand"}, nil))
	check := func(name string, c *http.Cookie) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/appearance.css", nil)
		r.AddCookie(c)
		rec := e.serve(r)
		if rec.Code != 200 || rec.Body.String() != adminCSS {
			t.Errorf("%s: %d, admin's stylesheet %v", name, rec.Code, rec.Body.String() == adminCSS)
		}
	}
	// Open mode with a stale cookie
	check("open mode, stale cookie", &http.Cookie{Name: sessionCookieName, Value: "stale"})
	// a locked instance: an invalid cookie and one of a deleted user
	e.accounts(t)
	id, anna := e.anna(t)
	check("locked, invalid cookie", &http.Cookie{Name: sessionCookieName, Value: "invalid"})
	if err := e.acc.DeleteUser(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	check("locked, deleted user's cookie", anna)
	// a session lookup that fails (the database answers an error) is no
	// session either: the admin's stylesheet, not a 5xx and not another's
	if _, err := e.d.Exec(`ALTER TABLE sessions RENAME TO sessions_gone`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.d.Exec(`ALTER TABLE sessions_gone RENAME TO sessions`) })
	if _, _, err := e.acc.Session(context.Background(), "any"); err == nil {
		t.Fatal("the session lookup did not fail")
	}
	check("locked, session lookup error", &http.Cookie{Name: sessionCookieName, Value: "any"})
}
