// Package covers downloads cover and person images into a local directory and
// maps stored image values to URLs.
//
// Convention: items.cover_path and people.image_path hold the remote URL until
// a download succeeded; afterwards they hold the file's base name relative to
// DATA_DIR/covers.
package covers

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// MaxImageBytes is the per-file limit of Download (2 MiB): background
// downloads fetch the source's covers (about 40 KB at the larger size) and a
// photo of every credited person (about 21 KB each), so anything near the
// limit is not a normal image and must not fill the disk unasked.
const MaxImageBytes = 2 << 20

// MaxUploadBytes is the per-file limit of Save (10 MiB): a cover the user
// uploads on purpose (a photo or scan) may be much larger than a source's
// image, and it is one file per item, not one per credited person.
const MaxUploadBytes = 10 << 20

var extensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
	"image/gif":  ".gif",
	"image/avif": ".avif",
}

// Src returns the URL to use in templates for a stored image value: remote
// URLs unchanged, "" for empty, otherwise /covers/<escaped name>.
func Src(path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return "/covers/" + url.PathEscape(path)
}

// downloadURL is the only URL shape Download accepts: an http(s) scheme
// (any case), a host with no userinfo (an "@" before the host can disguise
// it) and no whitespace, then an optional path, query or fragment on one
// line. It is the explicit request-forgery guard static analysis (CodeQL)
// recognises; what keeps a download off loopback and the local network is
// the default client's dialer check (refusePrivate), which it does not
// replace.
var downloadURL = regexp.MustCompile(`(?i)^https?://[^/?#@\s]+(?:[/?#].*)?$`)

// Download fetches an image over http(s) into dir and returns its file name
// (sha256 of the content plus an extension from the sniffed content, see
// sniffImage; the Content-Type header is ignored). Content that is not a
// jpeg, png, webp, gif or avif image is ErrNotImage. A nil hc means
// the default client: a 20s timeout, and connections (redirects included) only
// to public addresses, so a typed URL cannot reach loopback or the local
// network (ErrNotPublic). Content over MaxImageBytes is ErrTooLarge. No
// partial file is left on error. A URL outside the downloadURL shape (userinfo,
// whitespace, a line break) is refused before any request is made.
func Download(ctx context.Context, hc *http.Client, dir, rawURL string) (string, error) {
	if !downloadURL.MatchString(rawURL) {
		return "", fmt.Errorf("download cover: unsupported url %q", rawURL)
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("download cover: unsupported url %q", rawURL)
	}
	if hc == nil {
		hc = defaultClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", fmt.Errorf("download cover: %w", err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("download cover: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("download cover: %s returned status %d", rawURL, resp.StatusCode)
	}
	// the type comes from the content, never the Content-Type header: a
	// server can mislabel a file (an HTML error page as image/jpeg, an image
	// as application/octet-stream)
	name, err := writeHashed(dir, resp.Body, MaxImageBytes, sniffImage)
	if err != nil {
		return "", fmt.Errorf("download cover: %w", err)
	}
	return name, nil
}

// uploadTypes are the sniffed content types Save accepts. avif is absent
// because http.DetectContentType cannot recognise it; svg is deliberately
// excluded (scriptable).
var uploadTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
	"image/gif":  ".gif",
}

// ErrNotImage is returned by Save when the content is not an accepted image.
var ErrNotImage = errors.New("not a supported image (jpeg, png, webp or gif)")

// ErrTooLarge is returned for content over the limit (MaxImageBytes for
// Download, MaxUploadBytes for Save).
var ErrTooLarge = errors.New("image too large")

// Save stores an uploaded image into dir and returns its file name
// (<sha256 hex><ext>). The type is decided by sniffing the first 512 bytes,
// never by client-supplied metadata. At most MaxUploadBytes are accepted. No
// partial file is left on error.
func Save(dir string, r io.Reader) (string, error) {
	name, err := writeHashed(dir, r, MaxUploadBytes, func(head []byte) (string, error) {
		ext, ok := uploadTypes[http.DetectContentType(head)]
		if !ok {
			return "", ErrNotImage
		}
		return ext, nil
	})
	if err != nil {
		return "", fmt.Errorf("save cover: %w", err)
	}
	return name, nil
}

// SaveRestored stores a cover file of a backup archive into dir like Save,
// accepting every type Download stores: the sniffed types of Save plus AVIF,
// which http.DetectContentType cannot recognise and which is checked by its
// ISO-BMFF file type box (avif or avis as the major or a compatible brand).
// A downloaded cover's remote URL is not retained, so refusing its file
// would lose the cover.
func SaveRestored(dir string, r io.Reader) (string, error) {
	name, err := writeHashed(dir, r, MaxUploadBytes, sniffImage)
	if err != nil {
		return "", fmt.Errorf("save restored cover: %w", err)
	}
	return name, nil
}

// sniffImage returns the extension of the image head starts: the sniffed
// types of Save plus AVIF (IsAVIF), or ErrNotImage.
func sniffImage(head []byte) (string, error) {
	if ext, ok := uploadTypes[http.DetectContentType(head)]; ok {
		return ext, nil
	}
	if IsAVIF(head) {
		return ".avif", nil
	}
	return "", ErrNotImage
}

// IsAVIF reports whether head starts with an ISO-BMFF ftyp box whose major
// brand or any compatible brand is avif (still image) or avis (image
// sequence): files branded mif1 or miaf (HEIF/MIAF containers) carry avif
// only as a compatible brand. The brand list is read within the box's size,
// clamped to len(head): a box may claim to be larger than the bytes sniffed.
func IsAVIF(head []byte) bool {
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return false
	}
	if b := string(head[8:12]); b == "avif" || b == "avis" {
		return true
	}
	size := int(binary.BigEndian.Uint32(head[0:4]))
	if size < 16 { // no compatible brands
		return false
	}
	end := min(size, len(head))
	for off := 16; off+4 <= end; off += 4 {
		if b := string(head[off : off+4]); b == "avif" || b == "avis" {
			return true
		}
	}
	return false
}

// writeHashed reads r (at most limit bytes), asks pick for the extension given
// the first 512 bytes, and stores the content as <sha256><ext> in dir through
// a temp file and rename. Nothing is left behind on error.
func writeHashed(dir string, r io.Reader, limit int64, pick func(head []byte) (string, error)) (string, error) {
	r = io.LimitReader(r, limit+1)
	head := make([]byte, 512)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	head = head[:n]
	ext, err := pick(head)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: same mode as DATA_DIR/covers (cmd/allister)
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	h := sha256.New()
	total := int64(len(head))
	_, err = io.MultiWriter(tmp, h).Write(head)
	if err == nil {
		var m int64
		m, err = io.Copy(io.MultiWriter(tmp, h), r)
		total += m
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if total > limit {
		return "", ErrTooLarge
	}
	name := hex.EncodeToString(h.Sum(nil)) + ext
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return "", err
	}
	return name, nil
}

// ErrNotPublic is returned by Download's default client for an address that
// is not a public unicast address (loopback, private, link-local, ...).
var ErrNotPublic = errors.New("address is not public")

// cgnat is the shared address space of carrier-grade NAT (RFC 6598), which
// netip does not count as private.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// publicIP reports whether ip is a public unicast address. An IPv4-mapped
// IPv6 address is judged as the IPv4 address it carries.
func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip) &&
		ip != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// refusePrivate is a net.Dialer Control hook: it runs for every address the
// dialer connects to, after name resolution (so a name that resolves to a
// private address, or rebinds to one, is refused too) and for every redirect.
func refusePrivate(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrNotPublic, address)
	}
	if !publicIP(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrNotPublic, ap.Addr())
	}
	return nil
}

// maxRedirects bounds the redirects Download's default client follows.
const maxRedirects = 5

// defaultClient is Download's client when none is given: a 20s timeout, no
// proxy (a proxy would hide the target address from the check), connections
// only to public addresses and redirects only to http(s).
func defaultClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: refusePrivate}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	return &http.Client{
		Timeout:   20 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to unsupported scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
}

// StoredType returns the content type of name when it has the shape of the
// files the store writes (the sha256 of the content in hex plus a known
// image extension), so it is a plain file name: no path, no dots beyond the
// extension.
func StoredType(name string) (string, bool) {
	m := storedName.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	for t, ext := range extensions {
		if ext == "."+m[1] {
			return t, true
		}
	}
	return "", false
}
