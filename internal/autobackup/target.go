package autobackup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/netguard"
)

// Target is a remote place backups are uploaded to (WebDAV folder or S3
// bucket and prefix). Names are plain file names, never paths.
type Target interface {
	// Put stores size bytes from r under name, replacing an existing file.
	Put(ctx context.Context, name string, r io.Reader, size int64) error
	// List returns the names of the files directly in the target's folder
	// (or under its prefix), without the folder or prefix.
	List(ctx context.Context) ([]string, error)
	// Delete removes name; a name that is already gone is not an error.
	Delete(ctx context.Context, name string) error
}

// testBody is what TestTarget writes.
const testBody = "Allister checks that it can write here. This file is deleted at once.\n"

// TestTarget checks a target end to end: it writes a small file named
// allister-test-<random>.txt, finds it in the listing and deletes it.
func TestTarget(ctx context.Context, t Target) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	name := "allister-test-" + hex.EncodeToString(rnd[:]) + ".txt"
	if err := t.Put(ctx, name, strings.NewReader(testBody), int64(len(testBody))); err != nil {
		return fmt.Errorf("writing a test file: %w", err)
	}
	names, err := t.List(ctx)
	if err != nil {
		bestEffortDelete(ctx, t.Delete, name)
		return fmt.Errorf("listing the files: %w", err)
	}
	if !slices.Contains(names, name) {
		bestEffortDelete(ctx, t.Delete, name)
		return errors.New("the test file was written but is missing from the listing")
	}
	if err := t.Delete(ctx, name); err != nil {
		return fmt.Errorf("deleting the test file: %w", err)
	}
	return nil
}

// bestEffortDelete removes name after a failure. It outlives a cancelled
// caller for a short while; its own error is not reported.
func bestEffortDelete(ctx context.Context, del func(context.Context, string) error, name string) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = del(c, name)
}

// checkName refuses anything but a plain file name.
func checkName(name string) error {
	if name == "" || name == "." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid file name %q", name)
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return fmt.Errorf("invalid file name %q", name)
		}
	}
	return nil
}

// defaultClient has no overall timeout (an upload of hundreds of MiB can take
// long) but bounded connect, TLS and response-header waits.
func defaultClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 30 * time.Second
	// Counted from the end of the request body: some servers assemble a
	// large upload before they answer.
	tr.ResponseHeaderTimeout = 5 * time.Minute
	tr.ExpectContinueTimeout = time.Second
	return &http.Client{Transport: tr}
}

// PublicOnlyClient is the default client with connections to public
// addresses only (netguard): the uploads of a user who may not reach the
// host's local network (in Accounts mode, everyone but the admin unless the
// admin allows it).
func PublicOnlyClient() *http.Client { return netguard.PublicOnly(defaultClient()) }

// targetClient copies hc (or the default client) and turns off redirects: a
// redirected upload cannot replay its body, a signed request would not match
// and credentials must not follow to another host. A redirect is reported
// as its status.
func targetClient(hc *http.Client) *http.Client {
	if hc == nil {
		hc = defaultClient()
	}
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// requestBody returns the body and content length for an upload, never
// chunked.
func requestBody(r io.Reader, size int64) (io.ReadCloser, int64) {
	if size <= 0 {
		return http.NoBody, 0
	}
	return io.NopCloser(r), size
}

// errorBodyLimit bounds how much of an error response is read.
const errorBodyLimit = 4096

// maxDetail is the longest server message kept in an error, in characters.
const maxDetail = 200

// cleanBody makes an error response body safe to show: invalid UTF-8 and
// control characters removed (line breaks and tabs become spaces), runs of
// spaces collapsed, cut to maxDetail characters (an ellipsis included).
func cleanBody(b []byte) string {
	s := strings.ToValidUTF8(string(b), "")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxDetail {
		s = string([]rune(s)[:maxDetail-1]) + "…"
	}
	return s
}

// markupText returns the text of an XML or HTML body (an S3 or WebDAV
// error document, a proxy's error page) without its tags, or the body as it
// is when it is not markup.
func markupText(b []byte) []byte {
	trimmed := strings.TrimSpace(string(b))
	if !strings.HasPrefix(trimmed, "<") {
		return b
	}
	d := xml.NewDecoder(strings.NewReader(trimmed))
	d.Strict = false
	d.AutoClose = xml.HTMLAutoClose
	d.Entity = xml.HTMLEntity
	var out []string
	skip := 0 // inside <script> or <style>
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if n := strings.ToLower(t.Name.Local); n == "script" || n == "style" {
				skip++
			}
		case xml.EndElement:
			if n := strings.ToLower(t.Name.Local); (n == "script" || n == "style") && skip > 0 {
				skip--
			}
		case xml.CharData:
			if f := strings.TrimSpace(string(t)); f != "" && skip == 0 {
				out = append(out, f)
			}
		}
	}
	return []byte(strings.Join(out, " "))
}

// redactor removes credentials from text shown to the owner.
type redactor []string

// detail returns a cleaned server message, or "" when it looks like it echoes
// the request's credentials (some servers print the request headers).
func (rd redactor) detail(msg []byte) string {
	s := cleanBody(markupText(msg))
	lower := strings.ToLower(s)
	for _, bad := range []string{"authorization", "signature=", "credential="} {
		if strings.Contains(lower, bad) {
			return ""
		}
	}
	return rd.scrub(s)
}

// minScrub is the shortest secret scrubbed from messages: replacing one or
// two characters would mangle the text and hide nothing.
const minScrub = 4

// scrub replaces every known secret in s.
func (rd redactor) scrub(s string) string {
	for _, secret := range rd {
		if len(secret) >= minScrub {
			s = strings.ReplaceAll(s, secret, "[hidden]")
		}
	}
	return s
}

// transportError reports a failed request without its URL.
func (rd redactor) transportError(op string, err error) error {
	if errors.Is(err, netguard.ErrNotPublic) {
		// the resolved address is not shown: it would tell a user who may
		// not reach the local network what a name there resolves to
		return fmt.Errorf("%s: %w: the server is on a private network, which only the admin may use", op, netguard.ErrNotPublic)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if rd.scrub(err.Error()) != err.Error() {
		return fmt.Errorf("%s: %s", op, rd.scrub(err.Error()))
	}
	return fmt.Errorf("%s: %w", op, err)
}

// StatusError is an unexpected HTTP answer from a target.
type StatusError struct {
	Op     string // e.g. "WebDAV PUT x.zip"
	Code   int
	Detail string // cleaned server message, may be empty
}

func (e *StatusError) Error() string {
	msg := e.Op + ": HTTP " + strconv.Itoa(e.Code)
	if e.Code == http.StatusUnauthorized || e.Code == http.StatusForbidden {
		msg += ": access denied"
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// drain reads and discards the rest of a body so the connection is reused.
func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// readError reads (a bounded part of) an error response and closes it.
func readError(resp *http.Response) []byte {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	drain(resp)
	return b
}
