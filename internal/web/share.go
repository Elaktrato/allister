package web

// Share cards of the year in review: one card per plugin kind row (time,
// finished, top genres as chips, the favourite entry with its rating, up to
// three covers, the goals reached, "made with Allister") and one for
// everything (time per plugin, most finished plugin, top genre everywhere,
// goals overall). A card is pure geometry (shareEl, in a 1080 by 1350
// viewBox) built from the review's view model and drawn twice:
//
//   - on the page by review.html, inline, in the page's fonts with theme
//     classes (so it follows the palette, also the system preset's light
//     one), covers by their page URLs;
//   - as a downloadable SVG by GET /review/{year}/share/{name}.svg, which
//     app.js draws into a canvas and saves as PNG. That file loads nothing:
//     the bundled Inter font and the local covers are embedded as data URIs
//     (remote-only covers are left out, they would taint the canvas) and the
//     colours are the active palette's values written out (?scheme=light
//     picks the system preset's light palette, as the page does in a
//     browser that prefers light). Entries with a local cover come first,
//     so the file shows covers whenever there are local ones.
//
// No media kind is named here: names and labels come from the manifests.

import (
	"context"
	"encoding/base64"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
)

// The card's size: portrait, the PNG's pixel size too.
const (
	shareW      = 1080
	shareH      = 1350
	shareMargin = 90
	shareInner  = shareW - 2*shareMargin
	// shareMaxCover is the largest cover file embedded in a downloadable
	// card (a larger upload is left out rather than bloat the SVG).
	shareMaxCover = covers.MaxImageBytes
)

// shareCard is one share card: Name is its file name on the share route
// ("all" or the row's share name), Label its accessible name.
// File is the PNG's download name, SVGFile the SVG's (the link's
// download name when app.js does not run).
type shareCard struct {
	Name, Label   string
	URL           string
	File, SVGFile string
	Els           []shareEl
}

// shareEl is one drawn element. Kind: "bg" (the card background, drawn
// only in the downloadable file; the page draws it with the card's
// container), "glow" (the hue's corner glow), "rect", "text", "image".
// Role is the palette token of a rect or text (see shareRoles). Local is an
// image's stored cover file name ("" for a remote cover); Src its page URL.
type shareEl struct {
	Kind          string
	X, Y, W, H, R int
	Role, Opacity string
	Hue           int
	Text          string
	Size          int
	Bold          bool
	Anchor        string
	Spacing       int
	Src, Local    string
	// Chip marks a genre chip's background (data-chip in the file).
	Chip bool
}

// shareRoles are the palette tokens a card may paint with; review.html maps
// each to its theme class (share_role).
var shareRoles = []string{"text-strong", "text", "text-secondary", "text-muted", "text-faint", "link", "accent-icon", "success", "info", "warning"}

// shareHueRoles are the rotation's hues as tokens (review_hue's colours).
var shareHueRoles = [reviewHueCount]string{"accent-icon", "success", "info", "warning"}

// shareTextWidth estimates the drawn width of s at size px (Inter's
// average advance; bold is wider).
func shareTextWidth(s string, size int, bold bool) int {
	em := 0.56
	if bold {
		em = 0.6
	}
	return int(float64(utf8.RuneCountInString(s)*size)*em + 0.5)
}

// shareFit shortens s with an ellipsis until it fits limit px.
func shareFit(s string, size int, bold bool, limit int) string {
	if shareTextWidth(s, size, bold) <= limit {
		return s
	}
	r := []rune(s)
	for len(r) > 1 && shareTextWidth(string(r)+"…", size, bold) > limit {
		r = r[:len(r)-1]
	}
	return strings.TrimSpace(string(r)) + "…"
}

// shareCanvas collects a card's elements.
type shareCanvas struct{ els []shareEl }

func (c *shareCanvas) text(x, y, size int, bold bool, role, s string) *shareEl {
	c.els = append(c.els, shareEl{Kind: "text", X: x, Y: y, Size: size, Bold: bold, Role: role, Text: s})
	return &c.els[len(c.els)-1]
}

func (c *shareCanvas) rect(x, y, w, h, r int, role, opacity string) *shareEl {
	c.els = append(c.els, shareEl{Kind: "rect", X: x, Y: y, W: w, H: h, R: r, Role: role, Opacity: opacity})
	return &c.els[len(c.els)-1]
}

// kicker is a section heading: small, spaced capitals.
func (c *shareCanvas) kicker(y int, s string) {
	c.text(shareMargin, y, 26, true, "text-muted", strings.ToUpper(s)).Spacing = 4
}

// header draws the background, the glow, the year line and the title.
func (c *shareCanvas) header(year int, hue int, title string) {
	c.els = append(c.els, shareEl{Kind: "bg"}, shareEl{Kind: "glow", Hue: hue})
	c.text(shareMargin, 130, 28, true, "link", strconv.Itoa(year)+" IN REVIEW").Spacing = 6
	c.text(shareMargin, 215, 76, true, "text-strong", shareFit(title, 76, true, shareInner))
}

// footer signs the card.
func (c *shareCanvas) footer(year int) {
	c.rect(shareMargin, 1225, shareInner, 2, 0, "text-faint", "0.3")
	c.text(shareMargin, 1285, 30, false, "text-muted", "made with Allister")
	e := c.text(shareW-shareMargin, 1285, 30, true, "link", strconv.Itoa(year))
	e.Anchor = "end"
}

// shareFact is one value with its label in the facts row.
type shareFact struct{ Value, Label string }

// shareNameOf is a row's name on the share route: the plugin id when the
// plugin has one kind, else "<plugin>.<kind>" ("all" is the everything
// card, so a plugin with that id always takes the long form).
func shareNameOf(pluginID, kind string, kinds int) string {
	if kinds <= 1 && pluginID != "all" {
		return pluginID
	}
	return pluginID + "." + kind
}

func shareURL(year int, name string) string {
	return reviewURL(year) + "/share/" + name + ".svg"
}

func newShareCard(year int, name, label string, c *shareCanvas) *shareCard {
	base := "allister-" + strconv.Itoa(year) + "-" + name
	return &shareCard{Name: name, Label: label, URL: shareURL(year, name),
		File: base + ".png", SVGFile: base + ".svg", Els: c.els}
}

// goalsReached counts the reached goals.
func goalsReached(goals []goalView) int {
	n := 0
	for _, g := range goals {
		if g.Reached {
			n++
		}
	}
	return n
}

// buildRowShare is the share card of one plugin kind's row.
func buildRowShare(row reviewRow, year int, name string) *shareCard {
	c := &shareCanvas{}
	c.header(year, 0, row.Name)
	t := row.Total
	var facts []shareFact
	heroV, heroL := strconv.Itoa(t.Finished), t.FinishedLabel
	if t.HasTime {
		heroV, heroL = t.Time, strings.ToLower(t.TimeLabel)
		if t.Days != "" {
			heroL += " · " + t.Days
		}
		facts = append(facts, shareFact{strconv.Itoa(t.Finished), "finished"})
	}
	if t.HasUnits {
		facts = append(facts, shareFact{t.Units, strings.ToLower(t.UnitsLabel)})
	}
	if n := len(row.Goals.Goals); n > 0 {
		facts = append(facts, shareFact{strconv.Itoa(goalsReached(row.Goals.Goals)) + " of " + strconv.Itoa(n), "goals reached"})
	}
	if a := row.Achievements; a != nil {
		n := strconv.Itoa(a.Count)
		if row.HideTotal {
			heroV, heroL, facts = n, "achievements", facts[:0]
		} else if len(facts) < 3 {
			facts = append(facts, shareFact{n, "achievements"})
		}
	}
	c.text(shareMargin, 360, 130, true, "text-strong", shareFit(heroV, 130, true, shareInner))
	c.text(shareMargin, 412, 34, false, "text-secondary", shareFit(heroL, 34, false, shareInner))
	col := shareInner / 3
	for i, f := range facts {
		x := shareMargin + i*col
		c.text(x, 500, 60, true, "text-strong", shareFit(f.Value, 60, true, col-20))
		c.text(x, 542, 28, false, "text-muted", shareFit(f.Label, 28, false, col-20))
	}
	y := 610
	if row.Genres != nil && len(row.Genres.Bars) > 0 {
		c.kicker(y, "Top genres")
		x, cy := shareMargin, y+25
		for i, b := range row.Genres.Bars {
			if i == 3 {
				break
			}
			label := shareFit(b.Name, 30, true, shareInner-60)
			w := shareTextWidth(label, 30, true) + 60
			if x+w > shareW-shareMargin && x > shareMargin {
				x, cy = shareMargin, cy+76
			}
			c.rect(x, cy, w, 60, 30, "success", "0.16").Chip = true
			c.text(x+30, cy+41, 30, true, "success", label)
			x += w + 18
		}
		y = cy + 60 + 55
	}
	if len(row.Top) > 0 {
		fav := row.Top[0]
		c.kicker(y, "Favourite")
		c.text(shareMargin, y+60, 48, true, "text-strong", shareFit(fav.Title, 48, true, shareInner))
		if fav.Rated {
			c.text(shareMargin, y+105, 32, true, "warning", "Rated "+fav.Rating)
			y += 105
		} else {
			y += 60
		}
		// local covers first: the downloadable file leaves remote ones out
		var shown []reviewEntry
		for _, local := range []bool{true, false} {
			for _, e := range row.Top {
				if e.Cover != "" && (localCoverName(e.Cover) != "") == local && len(shown) < 3 {
					shown = append(shown, e)
				}
			}
		}
		// 2:3 covers, smaller when the genres took two lines
		ch := min(270, 1195-(y+30))
		cw, gap := ch*2/3, 28
		if len(shown) > 0 && ch >= 150 {
			for i, e := range shown {
				x := shareMargin + i*(cw+gap)
				c.rect(x, y+30, cw, ch, 14, "text-faint", "0.2")
				c.els = append(c.els, shareEl{Kind: "image", X: x, Y: y + 30, W: cw, H: ch, R: 14, Src: e.Cover, Local: localCoverName(e.Cover)})
			}
		}
	}
	c.footer(year)
	return newShareCard(year, name, row.Name, c)
}

// buildCompareShare is the everything card.
func buildCompareShare(cmp *reviewCompare, year int) *shareCard {
	c := &shareCanvas{}
	c.header(year, 3, "Everything")
	y := 320
	if len(cmp.Time) > 0 {
		c.kicker(y, "Where the time went")
		top := cmp.Time[0]
		c.text(shareMargin, y+80, 72, true, "text-strong", shareFit(strconv.Itoa(top.Pct)+"% "+top.Name, 72, true, shareInner))
		y += 135
		for i, b := range cmp.Time {
			if i == 4 {
				break
			}
			value := b.Value
			vw := shareTextWidth(value, 30, false)
			c.text(shareMargin, y, 30, false, "text", shareFit(b.Name, 30, false, shareInner-vw-30))
			c.text(shareW-shareMargin, y, 30, false, "text-secondary", value).Anchor = "end"
			c.rect(shareMargin, y+14, shareInner, 18, 9, "text-faint", "0.15")
			if w := b.Width * shareInner / 100; w > 0 {
				c.rect(shareMargin, y+14, max(w, 18), 18, 9, shareHueRoles[b.Hue%reviewHueCount], "")
			}
			y += 72
		}
		y += 20
	}
	if cmp.MostFinished != "" {
		c.kicker(y, "Most finished")
		c.text(shareMargin, y+70, 60, true, "text-strong", shareFit(cmp.MostFinished, 60, true, shareInner))
		c.text(shareMargin, y+112, 30, false, "text-secondary", strconv.Itoa(cmp.MostFinishedCount)+" finished")
		y += 175
	}
	if cmp.TopGenre != "" {
		c.kicker(y, "Top genre everywhere")
		c.text(shareMargin, y+70, 60, true, "success", shareFit(cmp.TopGenre, 60, true, shareInner))
		y += 135
	}
	if cmp.GoalsTotal > 0 && y+112 <= 1200 {
		c.kicker(y, "Goals overall")
		c.text(shareMargin, y+70, 60, true, "warning", strconv.Itoa(cmp.GoalsReached)+" of "+strconv.Itoa(cmp.GoalsTotal))
		c.text(shareMargin, y+112, 30, false, "text-secondary", "goals reached")
	}
	c.footer(year)
	return newShareCard(year, "all", "Everything", c)
}

// localCoverName is the stored file name behind a /covers/ URL ("" for a
// remote or no cover).
func localCoverName(src string) string {
	rest, ok := strings.CutPrefix(src, "/covers/")
	if !ok {
		return ""
	}
	name, err := url.PathUnescape(rest)
	if err != nil || name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return ""
	}
	return name
}

// getReviewShare serves a downloadable share card: GET
// /review/{year}/share/{name}.svg with name "all", a row's share name or
// its long form <plugin>.<kind>; ?scheme=light asks for the light palette
// (see writeShareSVG).
func (s *server) getReviewShare(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	notFound := func() {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such share card.", "")
	}
	year, ok := goalYear(r.PathValue("year"))
	name, isSVG := strings.CutSuffix(r.PathValue("name"), ".svg")
	if !ok || !isSVG || name == "" || strconv.Itoa(year) != r.PathValue("year") || year > s.currentYear(ctx) {
		notFound()
		return
	}
	v := &reviewPage{Year: year}
	if err := s.fillReview(ctx, v); err != nil {
		if errors.Is(err, library.ErrTooManyRows) {
			notFound()
			return
		}
		s.internalError(w, r, err)
		return
	}
	var card *shareCard
	if name == "all" && v.Compare != nil {
		card = v.Compare.Share
	}
	for _, row := range v.Rows {
		// the long form <plugin>.<kind> always works
		if card == nil && row.Share != nil && (row.Share.Name == name || strings.Replace(row.Key, "/", ".", 1) == name) {
			card = row.Share
		}
	}
	if card == nil {
		notFound()
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; font-src data:; img-src data:")
	h.Set("Cache-Control", "private, no-cache")
	var b strings.Builder
	s.writeShareSVG(ctx, &b, card, r.URL.Query().Get("scheme") == "light")
	w.Write([]byte(b.String()))
}

// shareFonts are the embedded Inter files (base64): the Latin subset, and
// the Latin Extended one for text that needs it. Inter is a variable font,
// so one file holds the regular and the bold weight.
var shareFonts = sync.OnceValues(func() (latin, ext string) {
	enc := func(name string) string {
		b, err := staticFS.ReadFile("static/fonts/" + name)
		if err != nil {
			panic("share fonts: " + err.Error()) // embedded: cannot fail
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	return enc("inter-latin-wght-v5.3.0.woff2"), enc("inter-latin-ext-wght-v5.3.0.woff2")
})

// shareNeedsExt reports whether text has a letter outside the Latin
// subset (Latin Extended and beyond; general punctuation is in Latin).
func shareNeedsExt(els []shareEl) bool {
	for _, e := range els {
		for _, r := range e.Text {
			if r >= 0x100 && (r < 0x2000 || r > 0x206F) {
				return true
			}
		}
	}
	return false
}

// coverDataURI reads a local cover as a data URI ("" when there is no such
// readable image within shareMaxCover).
func (s *server) coverDataURI(name string) string {
	if name == "" || s.deps.CoversDir == "" {
		return ""
	}
	root, err := os.OpenRoot(s.deps.CoversDir)
	if err != nil {
		return ""
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, shareMaxCover+1))
	if err != nil || len(b) == 0 || len(b) > shareMaxCover {
		return ""
	}
	ct := http.DetectContentType(b)
	switch {
	case ct == "image/jpeg" || ct == "image/png" || ct == "image/webp" || ct == "image/gif":
	case covers.IsAVIF(b):
		ct = "image/avif"
	default:
		return ""
	}
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(b)
}

// writeShareSVG writes the downloadable file of card: the active palette's
// colours, the embedded font, local covers as data URIs. light asks for the
// light palette, which only the system preset without a custom palette has
// (the page follows the browser's scheme there); otherwise it is ignored.
func (s *server) writeShareSVG(ctx context.Context, b *strings.Builder, card *shareCard, light bool) {
	res := s.appearanceFor(ctx).Resolved(ctx)
	pal := res.Colors
	if light && res.Preset == appearance.SystemPreset && !res.Custom && len(res.Light) > 0 {
		pal = res.Light
	}
	colour := func(role string) string {
		if c, ok := pal[role]; ok {
			return c
		}
		return pal["text"]
	}
	esc := html.EscapeString
	n := strconv.Itoa
	latin, ext := shareFonts()
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="` + n(shareW) + `" height="` + n(shareH) + `" viewBox="0 0 ` + n(shareW) + ` ` + n(shareH) + `" role="img" aria-label="` + esc(card.Label) + `">`)
	b.WriteString(`<style>@font-face{font-family:"Allister Share";font-style:normal;font-weight:100 900;src:url(data:font/woff2;base64,` + latin + `) format("woff2")}`)
	if shareNeedsExt(card.Els) {
		b.WriteString(`@font-face{font-family:"Allister Share Ext";font-style:normal;font-weight:100 900;src:url(data:font/woff2;base64,` + ext + `) format("woff2")}`)
	}
	b.WriteString(`text{font-family:"Allister Share","Allister Share Ext",sans-serif}</style>`)
	glow, clip := 0, 0
	for _, e := range card.Els {
		switch e.Kind {
		case "bg":
			b.WriteString(`<rect width="` + n(shareW) + `" height="` + n(shareH) + `" fill="` + colour("surface") + `"/>`)
		case "glow":
			glow++
			id := "glow" + n(glow)
			b.WriteString(`<defs><radialGradient id="` + id + `" cx="1" cy="0" r="1.1"><stop offset="0" stop-color="` + colour(shareHueRoles[e.Hue%reviewHueCount]) + `" stop-opacity="0.3"/><stop offset="1" stop-color="` + colour(shareHueRoles[e.Hue%reviewHueCount]) + `" stop-opacity="0"/></radialGradient></defs>`)
			b.WriteString(`<rect width="` + n(shareW) + `" height="` + n(shareH) + `" fill="url(#` + id + `)"/>`)
		case "rect":
			b.WriteString(`<rect x="` + n(e.X) + `" y="` + n(e.Y) + `" width="` + n(e.W) + `" height="` + n(e.H) + `" rx="` + n(e.R) + `" fill="` + colour(e.Role) + `"`)
			if e.Opacity != "" {
				b.WriteString(` fill-opacity="` + esc(e.Opacity) + `"`)
			}
			if e.Chip {
				b.WriteString(` data-chip=""`)
			}
			b.WriteString(`/>`)
		case "text":
			b.WriteString(`<text x="` + n(e.X) + `" y="` + n(e.Y) + `" font-size="` + n(e.Size) + `" font-weight="`)
			if e.Bold {
				b.WriteString("700")
			} else {
				b.WriteString("400")
			}
			b.WriteString(`" fill="` + colour(e.Role) + `"`)
			if e.Anchor != "" {
				b.WriteString(` text-anchor="` + esc(e.Anchor) + `"`)
			}
			if e.Spacing != 0 {
				b.WriteString(` letter-spacing="` + n(e.Spacing) + `"`)
			}
			b.WriteString(`>` + esc(e.Text) + `</text>`)
		case "image":
			if uri := s.coverDataURI(e.Local); uri != "" {
				clip++
				id := "cover" + n(clip)
				box := `x="` + n(e.X) + `" y="` + n(e.Y) + `" width="` + n(e.W) + `" height="` + n(e.H) + `"`
				b.WriteString(`<clipPath id="` + id + `"><rect ` + box + ` rx="` + n(e.R) + `"/></clipPath>`)
				b.WriteString(`<image ` + box + ` preserveAspectRatio="xMidYMid slice" clip-path="url(#` + id + `)" href="` + uri + `"/>`)
			}
		}
	}
	b.WriteString(`</svg>`)
}
