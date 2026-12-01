package web

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/library"
)

// jpegBytes is a tiny file that sniffs as a JPEG.
var jpegBytes = []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xff\xd9")

// seedShare is seedReview with the local cover file on disk.
func seedShare(t *testing.T) *fixtureEnv {
	t.Helper()
	e := seedReview(t)
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.covers, "earthsea.jpg"), jpegBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	return e
}

// getShare fetches a downloadable share card and checks the response.
func getShare(t *testing.T, e *fixtureEnv, target string) string {
	t.Helper()
	rec := e.get(target)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status %d: %s", target, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("%s: Content-Type %q", target, ct)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%s: no nosniff", target)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script-src") {
		t.Errorf("%s: Content-Security-Policy %q", target, csp)
	}
	return rec.Body.String()
}

// assertSelfContained: every reference of the SVG is a data URI or a
// fragment, so drawing it into a canvas loads nothing and taints nothing.
func assertSelfContained(t *testing.T, svg string) {
	t.Helper()
	for _, m := range regexp.MustCompile(`(?i)href\s*=\s*["']([^"']*)`).FindAllStringSubmatch(svg, -1) {
		if !strings.HasPrefix(m[1], "data:") && !strings.HasPrefix(m[1], "#") {
			t.Errorf("external href %q", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`(?i)url\(\s*["']?([^"')]*)`).FindAllStringSubmatch(svg, -1) {
		if !strings.HasPrefix(m[1], "data:") && !strings.HasPrefix(m[1], "#") {
			t.Errorf("external url( %q", m[1])
		}
	}
	rest := strings.ReplaceAll(svg, `xmlns="http://www.w3.org/2000/svg"`, "")
	if strings.Contains(rest, "http://") || strings.Contains(rest, "https://") {
		t.Error("the SVG names an http(s) address")
	}
	for _, bad := range []string{"<script", "<foreignObject", "@import"} {
		if strings.Contains(rest, bad) {
			t.Errorf("the SVG contains %q", bad)
		}
	}
	if regexp.MustCompile(`\son[a-z]+\s*=`).MatchString(rest) {
		t.Error("the SVG carries an event handler attribute")
	}
}

func TestShareSVGSelfContained(t *testing.T) {
	e := seedShare(t)
	for _, name := range []string{"book", "anime", "all"} {
		svg := getShare(t, e, "/review/2026/share/"+name+".svg")
		assertSelfContained(t, svg)
		mustContain(t, svg, `width="1080"`, `height="1350"`, `viewBox="0 0 1080 1350"`,
			"@font-face", "data:font/woff2;base64,", "font-weight", "made with Allister", "2026")
	}
}

func TestShareCardPerPlugin(t *testing.T) {
	e := seedShare(t)
	svg := getShare(t, e, "/review/2026/share/book.svg")
	// finished, top 3 genres as chips, the favourite with its rating, the
	// goals reached, the local cover embedded, the remote one left out
	mustContain(t, svg, "Books", ">4<", "finished", "Classic", "SciFi", "Fantasy",
		"Earthsea", "Rated 9", "1 of 2", "goals reached", "data:image/jpeg;base64,")
	mustNotContain(t, svg, "img.example", "Horror", "Mystery")
	if n := strings.Count(svg, "data-chip"); n != 3 {
		t.Errorf("%d genre chips, want 3", n)
	}
	if n := strings.Count(svg, "<image"); n != 1 {
		t.Errorf("%d covers, want 1 (the local one)", n)
	}
	// a kind with a time measure shows its time
	mustContain(t, getShare(t, e, "/review/2026/share/anime.svg"), "4h 48m", "Death Note", "Rated 8")
}

func TestShareCardEverything(t *testing.T) {
	e := seedShare(t)
	svg := getShare(t, e, "/review/2026/share/all.svg")
	mustContain(t, svg, "Everything", "WHERE THE TIME WENT", "100% Anime", "4h 48m",
		"MOST FINISHED", "Books", "TOP GENRE EVERYWHERE", "Classic", "1 of 3", "goals reached")
	// no favourite across plugins
	mustNotContain(t, svg, "Earthsea", "Rated")
}

// TestShareCardUsesThemeColours: the downloadable card is drawn in the
// active palette's colours.
func TestShareCardUsesThemeColours(t *testing.T) {
	e := seedShare(t)
	ctx := context.Background()
	mid, _ := appearance.PresetByID("midnight")
	paper, _ := appearance.PresetByID("paper")
	svg := getShare(t, e, "/review/2026/share/book.svg")
	mustContain(t, svg, mid.Colors["surface"], mid.Colors["text-strong"])
	if err := e.set.Set(ctx, appearance.KeyPreset, "paper"); err != nil {
		t.Fatal(err)
	}
	svg = getShare(t, e, "/review/2026/share/book.svg")
	mustContain(t, svg, paper.Colors["surface"], paper.Colors["text-strong"])
	mustNotContain(t, svg, mid.Colors["surface"])
}

func TestShareCardNotFound(t *testing.T) {
	e := seedShare(t)
	for _, target := range []string{
		"/review/2026/share/tv.svg",      // no activity in the year
		"/review/2026/share/nope.svg",    // no such plugin
		"/review/2026/share/book",        // no extension
		"/review/2026/share/book.png",    // not an SVG
		"/review/2024/share/all.svg",     // nothing finished
		"/review/2027/share/all.svg",     // future year
		"/review/x/share/all.svg",        // not a year
		"/review/2026/share/book.x.svg",  // no such kind
		"/review/2026/share/.svg",        // empty
		"/review/2026/share/book.book.x", // not an SVG
	} {
		if rec := e.get(target); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", target, rec.Code)
		}
	}
	if rec := e.get("/review/2026/share/book.book.svg"); rec.Code != http.StatusOK {
		t.Errorf("plugin.kind form: status %d", rec.Code)
	}
}

// TestReviewPageShowsShareCards: the page shows each card inline (page
// fonts, page cover URLs, theme classes) with a download button that
// app.js turns into a PNG.
func TestReviewPageShowsShareCards(t *testing.T) {
	e := seedShare(t)
	b := e.get("/review/2026").Body.String()
	book := reviewSection(t, b, `data-review="book/book"`)
	mustContain(t, book, `data-share-card`, `data-share-download`, `href="/review/2026/share/book.svg"`,
		`data-share-file="allister-2026-book.png"`, "Download as image", "made with Allister",
		`href="/covers/earthsea.jpg"`, `href="https://img.example/dune.jpg"`)
	cmp := reviewSection(t, b, "data-compare")
	mustContain(t, cmp, `href="/review/2026/share/all.svg"`, `data-share-file="allister-2026-all.png"`)
	mustNotContain(t, b, "@font-face", "data:font/")
}

// TestAppJSDrawsShareCards: the PNG export lives in app.js: the SVG drawn
// into a 1080 by 1350 canvas, saved as PNG.
func TestAppJSDrawsShareCards(t *testing.T) {
	js, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(js), "[data-share-download]", "data-share-file", "1080", "1350", "toBlob", `"image/png"`)
}

// TestShareRolesAreThemeClasses: review.html paints each role of a share
// card with the theme class of that very token, so the inline card and the
// downloadable one use the same colours.
func TestShareRolesAreThemeClasses(t *testing.T) {
	m, err := appearance.LoadTailwindMap("../appearance/tailwind-map.json")
	if err != nil {
		t.Fatal(err)
	}
	tmpl := parsePages()["review"]
	for _, role := range append(shareRoles, shareHueRoles[:]...) {
		var b strings.Builder
		if err := tmpl.ExecuteTemplate(&b, "share_role", role); err != nil {
			t.Fatal(err)
		}
		class, ok := strings.CutPrefix(b.String(), "text-")
		if !ok || m["textColor"][class] != role {
			t.Errorf("role %s is painted with %q", role, b.String())
		}
		if !appearance.IsToken(role) {
			t.Errorf("role %s is not a palette token", role)
		}
	}
}

func TestLocalCoverName(t *testing.T) {
	for src, want := range map[string]string{
		"/covers/a%20b.jpg":         "a b.jpg",
		"/covers/x.png":             "x.png",
		"https://img.example/x.jpg": "",
		"":                          "",
		"/covers/..%2Fsecret":       "",
		"/covers/%2E%2E":            "",
		"/covers/sub%2Fx.jpg":       "",
		"/elsewhere/x.jpg":          "",
		"/covers/%zz":               "",
	} {
		if got := localCoverName(src); got != want {
			t.Errorf("localCoverName(%q) = %q, want %q", src, got, want)
		}
	}
}

// TestShareCardLeavesOutUnusableCovers: a cover file that is missing, not
// an image or over the size limit is left out of the downloadable card.
func TestShareCardLeavesOutUnusableCovers(t *testing.T) {
	e := seedShare(t)
	path := filepath.Join(e.covers, "earthsea.jpg")
	for name, content := range map[string][]byte{
		"not an image": []byte("<svg xmlns='http://www.w3.org/2000/svg'/>"),
		"too large":    append(append([]byte{}, jpegBytes...), make([]byte, shareMaxCover)...),
	} {
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
		svg := getShare(t, e, "/review/2026/share/book.svg")
		if strings.Contains(svg, "<image") {
			t.Errorf("%s: cover embedded", name)
		}
		assertSelfContained(t, svg)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(getShare(t, e, "/review/2026/share/book.svg"), "<image") {
		t.Error("missing file: cover embedded")
	}
}

// TestShareCardLightScheme: with the system preset the page follows the
// browser's colour scheme, so ?scheme=light draws the light palette; any
// other preset, and a custom palette, ignore the parameter.
func TestShareCardLightScheme(t *testing.T) {
	e := seedShare(t)
	ctx := context.Background()
	dark, _ := appearance.PresetByID(appearance.SystemDark)
	light, _ := appearance.PresetByID(appearance.SystemLight)
	// bg is the card's background rect in a given colour
	bg := func(c string) string { return `<rect width="1080" height="1350" fill="` + c + `"/>` }
	if err := e.set.Set(ctx, appearance.KeyPreset, appearance.SystemPreset); err != nil {
		t.Fatal(err)
	}
	svg := getShare(t, e, "/review/2026/share/book.svg")
	mustContain(t, svg, bg(dark.Colors["surface"]))
	svg = getShare(t, e, "/review/2026/share/book.svg?scheme=light")
	mustContain(t, svg, bg(light.Colors["surface"]), light.Colors["text-strong"])
	mustNotContain(t, svg, bg(dark.Colors["surface"]))
	svg = getShare(t, e, "/review/2026/share/book.svg?scheme=dark")
	mustContain(t, svg, bg(dark.Colors["surface"]))

	// another preset ignores it
	if err := e.set.Set(ctx, appearance.KeyPreset, "midnight"); err != nil {
		t.Fatal(err)
	}
	svg = getShare(t, e, "/review/2026/share/book.svg?scheme=light")
	mustContain(t, svg, bg(dark.Colors["surface"]))
	mustNotContain(t, svg, bg(light.Colors["surface"]))

	// so does a custom palette over the system preset
	if err := e.set.Set(ctx, appearance.KeyPreset, appearance.SystemPreset); err != nil {
		t.Fatal(err)
	}
	custom := map[string]string{}
	for k, v := range dark.Colors {
		custom[k] = v
	}
	custom["surface"] = "#123456"
	raw, err := json.Marshal(custom)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.set.Set(ctx, appearance.KeyPalette, string(raw)); err != nil {
		t.Fatal(err)
	}
	svg = getShare(t, e, "/review/2026/share/book.svg?scheme=light")
	mustContain(t, svg, bg("#123456"))
	mustNotContain(t, svg, bg(light.Colors["surface"]))
}

// TestAppJSAsksForTheLightScheme: the PNG export asks for the light card
// when the browser prefers a light scheme.
func TestAppJSAsksForTheLightScheme(t *testing.T) {
	js, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(js), `matchMedia("(prefers-color-scheme: light)")`, "scheme=light")
}

// TestShareSVGIsWellFormedXML: a title and a genre with XML's special
// characters still give a file encoding/xml reads to the end.
func TestShareSVGIsWellFormedXML(t *testing.T) {
	e := seedShare(t)
	nasty := `A <b> & "q" 'x'`
	e.addFixture(t, "book", "book", statsBookItem("x1", nasty, 100, `<&"'>`),
		library.Entry{Status: library.Completed, FinishedOn: day(2026, 6, 1)})
	svg := getShare(t, e, "/review/2026/share/book.svg")
	mustContain(t, svg, "&lt;&amp;&#34;&#39;&gt;")
	d := xml.NewDecoder(strings.NewReader(svg))
	for {
		_, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("not well-formed: %v", err)
		}
	}
}

// TestShareCoversPreferLocal: the card takes entries with a local cover
// first, so the downloadable file (which leaves remote covers out) shows
// covers whenever there are local ones.
func TestShareCoversPreferLocal(t *testing.T) {
	row := reviewRow{Name: "Books", Top: []reviewEntry{
		{Title: "R1", Cover: "https://img.example/1.jpg"},
		{Title: "R2", Cover: "https://img.example/2.jpg"},
		{Title: "R3", Cover: "https://img.example/3.jpg"},
		{Title: "L1", Cover: "/covers/l1.jpg"},
		{Title: "N"},
	}}
	var locals, srcs []string
	for _, el := range buildRowShare(row, 2026, "book").Els {
		if el.Kind == "image" {
			srcs = append(srcs, el.Src)
			locals = append(locals, el.Local)
		}
	}
	if len(srcs) != 3 || locals[0] != "l1.jpg" || srcs[1] != "https://img.example/1.jpg" || srcs[2] != "https://img.example/2.jpg" {
		t.Fatalf("covers %v (local %v)", srcs, locals)
	}
}
