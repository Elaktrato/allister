// Package httperr turns the error answers of outside HTTP servers (backup
// targets, notification services) into text that is safe to show the owner:
// bounded, readable and without the credentials the request carried.
package httperr

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/netguard"
)

// BodyLimit bounds how much of an error response is read.
const BodyLimit = 4096

// MaxDetail is the longest server message kept in an error, in characters.
const MaxDetail = 200

// MinScrub is the shortest secret replaced inside a message: replacing one to
// three characters would mangle the text. A shorter secret that occurs in a
// message hides the whole message instead.
const MinScrub = 4

// hidden replaces a secret in a message.
const hidden = "[hidden]"

// Drain reads and discards the rest of a body so the connection is reused.
func Drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// ReadError reads (a bounded part of) an error response and closes it.
func ReadError(resp *http.Response) []byte {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, BodyLimit))
	Drain(resp)
	return b
}

// CleanBody makes an error response body safe to show: invalid UTF-8 and
// control characters removed (line breaks and tabs become spaces), runs of
// spaces collapsed, cut to MaxDetail characters (an ellipsis included).
func CleanBody(b []byte) string {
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
	if utf8.RuneCountInString(s) > MaxDetail {
		s = string([]rune(s)[:MaxDetail-1]) + "…"
	}
	return s
}

// MarkupText returns the text of an XML or HTML body (an S3 or WebDAV error
// document, a proxy's error page) without its tags, or the body as it is
// when it is not markup.
func MarkupText(b []byte) []byte {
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

// Redactor removes credentials from text shown to the owner.
type Redactor struct {
	// Secrets are the request's credentials; empty ones are ignored.
	Secrets []string
	// Markers are lower-case words that show a message echoes the request
	// (some servers print the request headers): such a message is dropped.
	Markers []string
}

// Detail returns a cleaned server message, or "" when it looks like it
// echoes the request's credentials or holds a secret too short to replace.
func (rd Redactor) Detail(msg []byte) string {
	s := CleanBody(MarkupText(msg))
	lower := strings.ToLower(s)
	for _, bad := range rd.Markers {
		if strings.Contains(lower, bad) {
			return ""
		}
	}
	s, ok := rd.scrub(s)
	if !ok {
		return ""
	}
	return s
}

// Scrub replaces every known secret in s; a secret shorter than MinScrub
// that occurs in s hides all of s.
func (rd Redactor) Scrub(s string) string {
	out, ok := rd.scrub(s)
	if !ok {
		return hidden
	}
	return out
}

// scrub replaces the secrets of at least MinScrub bytes; ok is false when a
// shorter one occurs in s.
func (rd Redactor) scrub(s string) (string, bool) {
	for _, secret := range rd.Secrets {
		switch {
		case secret == "":
		case len(secret) < MinScrub:
			if strings.Contains(s, secret) {
				return "", false
			}
		default:
			s = strings.ReplaceAll(s, secret, hidden)
		}
	}
	return s, true
}

// TransportError reports a failed request as op: cause, without its URL
// (which can hold user info) and with the secrets scrubbed. The cause stays
// wrapped when nothing needed scrubbing.
func (rd Redactor) TransportError(op string, err error) error {
	if errors.Is(err, netguard.ErrNotPublic) {
		// the resolved address is not shown: it would tell a user who may
		// not reach the local network what a name there resolves to
		return fmt.Errorf("%s: %w: the server is on a private network, which only the admin may use", op, netguard.ErrNotPublic)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if s := rd.Scrub(err.Error()); s != err.Error() {
		return fmt.Errorf("%s: %s", op, s)
	}
	return fmt.Errorf("%s: %w", op, err)
}
