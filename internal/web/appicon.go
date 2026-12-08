package web

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/allister/allister/internal/appearance"
)

// The logo: a bookmark ribbon with an "A" cut out, on a rounded square in
// the accent colour. All geometry lives in a 96 x 96 box. The square is
// the accent token, the ribbon the accent text token and the A is drawn
// in the accent again, so the logo follows presets and custom palettes
// like the share cards do. Below smallLogoPx the A is dropped.
const (
	logoBox     = 96.0
	logoRadius  = 22.0
	logoStroke  = 5.0
	smallLogoPx = 48
	// ribbonPath and aPath are the SVG forms of ribbon and A.
	ribbonPath = "M30 18h36v62l-18-12-18 12z"
	aPath      = "M40 56l8-22 8 22M43 49h10"
	// maskableScale shrinks the logo of the maskable icon. Its safe zone is
	// the circle of 40% of the width (radius 38.4 of the 96 units); the
	// ribbon's farthest corner is about 36.7 units from the centre, so it
	// would fit unscaled, and 0.9 (about 33) leaves a margin for launchers
	// that crop a little more.
	maskableScale = 0.9
	samples       = 4 // supersampling per axis
)

// publicPaths are answered without any session: the browser fetches the
// icons and the manifest without credentials, so a future login must
// leave them open.
var publicPaths = []string{"/icon.svg", "/favicon.svg", "/favicon.ico", "/icon-180.png", "/icon-192.png", "/icon-512.png", "/icon-maskable-512.png", "/manifest.webmanifest"}

type pt struct{ x, y float64 }

var ribbonPoly = []pt{{30, 18}, {66, 18}, {66, 80}, {48, 68}, {30, 80}}

// aStrokes are the segments of the A (the apex with its two legs, then the
// bar); strokes are round-capped and round-joined, so each segment is a
// capsule.
var aStrokes = [][2]pt{{{40, 56}, {48, 34}}, {{48, 34}, {56, 56}}, {{43, 49}, {53, 49}}}

func inPoly(p pt, poly []pt) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		a, b := poly[i], poly[j]
		if (a.y > p.y) != (b.y > p.y) && p.x < (b.x-a.x)*(p.y-a.y)/(b.y-a.y)+a.x {
			in = !in
		}
	}
	return in
}

func nearSegment(p, a, b pt, r float64) bool {
	dx, dy := b.x-a.x, b.y-a.y
	t := ((p.x-a.x)*dx + (p.y-a.y)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(p.x-(a.x+t*dx), p.y-(a.y+t*dy)) <= r
}

func inRoundedSquare(p pt) bool {
	cx := math.Max(logoRadius, math.Min(logoBox-logoRadius, p.x))
	cy := math.Max(logoRadius, math.Min(logoBox-logoRadius, p.y))
	return p.x >= 0 && p.y >= 0 && p.x <= logoBox && p.y <= logoBox && math.Hypot(p.x-cx, p.y-cy) <= logoRadius
}

// logoSpec describes one rendering: whether the square is rounded (else
// full bleed), whether the A is drawn and the scale of the ribbon about
// the centre.
type logoSpec struct {
	bleed, withA bool
	scale        float64
}

// logoPixel is the colour at p (box coordinates) over the accent a and the
// ribbon colour r; alpha 0 is outside the square.
func (l logoSpec) logoPixel(p pt, a, r color.NRGBA) color.NRGBA {
	if !l.bleed && !inRoundedSquare(p) {
		return color.NRGBA{}
	}
	if l.scale != 1 { // map back into the unscaled geometry; the ribbon is centred at y 49
		p = pt{48 + (p.x-48)/l.scale, 49 + (p.y-48)/l.scale}
	}
	if inPoly(p, ribbonPoly) {
		if l.withA {
			for _, s := range aStrokes {
				if nearSegment(p, s[0], s[1], logoStroke/2) {
					return a
				}
			}
		}
		return r
	}
	return a
}

// renderLogo draws the logo at size x size pixels, 4x4 supersampled.
func renderLogo(size int, l logoSpec, accent, ribbon color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	k := logoBox / float64(size)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b, a, n int
			for sy := 0; sy < samples; sy++ {
				for sx := 0; sx < samples; sx++ {
					p := pt{(float64(x) + (float64(sx)+0.5)/samples) * k, (float64(y) + (float64(sy)+0.5)/samples) * k}
					c := l.logoPixel(p, accent, ribbon)
					// premultiplied sums so edges blend into transparency
					r += int(c.R) * int(c.A)
					g += int(c.G) * int(c.A)
					b += int(c.B) * int(c.A)
					a += int(c.A)
					n++
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(r / a & 0xff), uint8(g / a & 0xff), uint8(b / a & 0xff), uint8(a / n & 0xff)})
		}
	}
	return img
}

func parseHex(s string) (color.NRGBA, bool) {
	if len(s) != 7 || s[0] != '#' {
		return color.NRGBA{}, false
	}
	v, err := strconv.ParseUint(s[1:], 16, 32)
	if err != nil {
		return color.NRGBA{}, false
	}
	return color.NRGBA{uint8(v >> 16 & 0xff), uint8(v >> 8 & 0xff), uint8(v & 0xff), 0xff}, true
}

// hexOr is the colour s, or def when s is not a #rrggbb value (tokens are
// validated, so only a corrupt palette gets here; the icon is then drawn in
// the fallback instead of transparent).
func hexOr(s string, def color.NRGBA) color.NRGBA {
	if c, ok := parseHex(s); ok {
		return c
	}
	return def
}

// logoSVG is the vector logo; plain is the ribbon-only form.
func logoSVG(accent, ribbon string, plain bool) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" width="96" height="96"><rect width="96" height="96" rx="%g" fill="%s"/><path d="%s" fill="%s"/>`, logoRadius, accent, ribbonPath, ribbon)
	if !plain {
		fmt.Fprintf(&b, `<path d="%s" fill="none" stroke="%s" stroke-width="%g" stroke-linecap="round" stroke-linejoin="round"/>`, aPath, accent, logoStroke)
	}
	b.WriteString("</svg>")
	return []byte(b.String())
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	_ = enc.Encode(&buf, img) // writing to a buffer cannot fail
	return buf.Bytes()
}

// encodeICO packs PNG images into an ICO file (PNG-in-ICO).
func encodeICO(sizes []int, pngs [][]byte) []byte {
	le := binary.LittleEndian
	b := le.AppendUint16(nil, 0) // reserved
	b = le.AppendUint16(b, 1)    // type: icon
	b = le.AppendUint16(b, uint16(len(pngs)&0xffff))
	off := 6 + 16*len(pngs)
	for i, p := range pngs {
		b = append(b, byte(sizes[i]&0xff), byte(sizes[i]&0xff), 0, 0) // width, height (0 = 256), palette, reserved
		b = le.AppendUint16(b, 1)                                     // planes
		b = le.AppendUint16(b, 32)                                    // bits per pixel
		b = le.AppendUint32(b, uint32(len(p)&0xffffffff))
		b = le.AppendUint32(b, uint32(off&0xffffffff))
		off += len(p)
	}
	for _, p := range pngs {
		b = append(b, p...)
	}
	return b
}

// iconKit renders every icon asset of one appearance version.
type iconKit struct {
	accent, ribbon string
	bg, light      string // theme colours; light is "" unless the system preset follows the browser
}

func kitOf(res appearance.Resolved) iconKit {
	k := iconKit{accent: res.Colors["accent"], ribbon: res.Colors["accent-text"], bg: res.Colors["bg"]}
	if res.Light != nil {
		k.light = res.Light["bg"]
	}
	return k
}

func (k iconKit) png(size int, l logoSpec) []byte {
	if size < smallLogoPx {
		l.withA = false
	}
	return encodePNG(renderLogo(size, l, hexOr(k.accent, color.NRGBA{0x4f, 0x46, 0xe5, 0xff}), hexOr(k.ribbon, color.NRGBA{0xff, 0xff, 0xff, 0xff})))
}

// iconAssets are the served icon files (path -> content type and render).
var iconAssets = map[string]struct {
	ctype  string
	render func(iconKit) []byte
}{
	"/icon.svg":     {"image/svg+xml", func(k iconKit) []byte { return logoSVG(k.accent, k.ribbon, false) }},
	"/favicon.svg":  {"image/svg+xml", func(k iconKit) []byte { return logoSVG(k.accent, k.ribbon, true) }},
	"/icon-180.png": {"image/png", func(k iconKit) []byte { return k.png(180, logoSpec{bleed: true, withA: true, scale: 1}) }},
	"/icon-192.png": {"image/png", func(k iconKit) []byte { return k.png(192, logoSpec{withA: true, scale: 1}) }},
	"/icon-512.png": {"image/png", func(k iconKit) []byte { return k.png(512, logoSpec{withA: true, scale: 1}) }},
	"/icon-maskable-512.png": {"image/png", func(k iconKit) []byte {
		return k.png(512, logoSpec{bleed: true, withA: true, scale: maskableScale})
	}},
	"/favicon.ico": {"image/x-icon", func(k iconKit) []byte {
		sizes := []int{16, 32}
		return encodeICO(sizes, [][]byte{k.png(16, logoSpec{scale: 1}), k.png(32, logoSpec{scale: 1})})
	}},
}

// iconCacheVersions caps the appearance versions iconCache keeps: every
// user has their own, and users who view in turn should not render each
// other's icons away.
const iconCacheVersions = 8

// iconCache keeps the rendered assets of the newest appearance versions (a
// version is a content hash, so one version's files are the same for any
// user).
type iconCache struct {
	mu    sync.Mutex
	order []string // versions, oldest first
	files map[string]map[string][]byte
}

func (c *iconCache) get(version, path string, render func() []byte) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files == nil {
		c.files = map[string]map[string][]byte{}
	}
	files, ok := c.files[version]
	if !ok {
		if len(c.order) >= iconCacheVersions {
			delete(c.files, c.order[0])
			c.order = c.order[1:]
		}
		files = map[string][]byte{}
		c.files[version], c.order = files, append(c.order, version)
	}
	if b, ok := files[path]; ok {
		return b
	}
	b := render()
	files[path] = b
	return b
}

var iconFiles iconCache

// serveVersioned answers an appearance-derived file: an ETag of the
// viewer's appearance version, revalidated on every use (the page links
// carry ?v=, but the manifest and a bookmarked icon may not), 304 on a
// match. It varies by cookie: each user has their own appearance.
func serveVersioned(w http.ResponseWriter, r *http.Request, version, ctype string, body func() []byte) {
	h := w.Header()
	etag := `"` + version + `"`
	h.Set("ETag", etag)
	h.Set("Cache-Control", "no-cache")
	h.Add("Vary", "Cookie")
	h.Set("X-Content-Type-Options", "nosniff")
	if inm := r.Header.Get("If-None-Match"); inm != "" && (inm == etag || inm == "W/"+etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", ctype)
	w.Write(body())
}

// mountIcons mounts the logo, favicons and the web app manifest. They are
// public paths (see publicPaths).
func (s *server) mountIcons(mux *routeMux) {
	for path, a := range iconAssets {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			// one snapshot: the version and the colours come from the same state
			res, v := s.viewerAppearance(r).Snapshot(r.Context())
			serveVersioned(w, r, v, a.ctype, func() []byte {
				return iconFiles.get(v, path, func() []byte { return a.render(kitOf(res)) })
			})
		})
	}
	mux.HandleFunc("GET /manifest.webmanifest", s.getManifest)
}

func (s *server) getManifest(w http.ResponseWriter, r *http.Request) {
	res, v := s.viewerAppearance(r).Snapshot(r.Context())
	k := kitOf(res)
	serveVersioned(w, r, v, "application/manifest+json", func() []byte {
		type icon struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Type    string `json:"type"`
			Purpose string `json:"purpose,omitempty"`
		}
		doc := struct {
			Name            string `json:"name"`
			ShortName       string `json:"short_name"`
			Description     string `json:"description"`
			StartURL        string `json:"start_url"`
			Scope           string `json:"scope"`
			Display         string `json:"display"`
			ThemeColor      string `json:"theme_color"`
			BackgroundColor string `json:"background_color"`
			Icons           []icon `json:"icons"`
		}{"Allister", "Allister", "Self-hosted media tracker", "/", "/", "standalone", k.bg, k.bg, []icon{
			{"/icon-192.png?v=" + v, "192x192", "image/png", "any"},
			{"/icon-512.png?v=" + v, "512x512", "image/png", "any"},
			{"/icon-maskable-512.png?v=" + v, "512x512", "image/png", "maskable"},
		}}
		b, _ := json.Marshal(doc) // plain strings: cannot fail
		return b
	})
}

// iconLinks is the head markup for the icons, the manifest and the theme
// colour (the system preset gets a light and a dark variant). Colours are
// validated hex values; the version is a hex hash.
func (s *server) iconLinks(res appearance.Resolved, version string) []byte {
	q := "?v=" + template.HTMLEscapeString(version)
	k := kitOf(res)
	var b strings.Builder
	fmt.Fprintf(&b, `<link rel="icon" type="image/svg+xml" href="/favicon.svg%s">`+"\n  ", q)
	fmt.Fprintf(&b, `<link rel="icon" sizes="32x32" href="/favicon.ico%s">`+"\n  ", q)
	fmt.Fprintf(&b, `<link rel="apple-touch-icon" href="/icon-180.png%s">`+"\n  ", q)
	fmt.Fprintf(&b, `<link rel="manifest" href="/manifest.webmanifest%s">`+"\n  ", q)
	if k.light != "" {
		fmt.Fprintf(&b, `<meta name="theme-color" content="%s" media="(prefers-color-scheme: light)">`+"\n  ", k.light)
		fmt.Fprintf(&b, `<meta name="theme-color" content="%s" media="(prefers-color-scheme: dark)">`, k.bg)
	} else {
		fmt.Fprintf(&b, `<meta name="theme-color" content="%s">`, k.bg)
	}
	return []byte(b.String())
}
