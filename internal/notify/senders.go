package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/netguard"
)

// endpoint is the common part of the three targets: one URL, a client that
// never follows redirects and the secrets to keep out of errors.
type endpoint struct {
	name string // "Gotify", "ntfy", "Webhook"
	base *url.URL
	err  error // a bad URL, reported by Send
	hc   *http.Client
	rd   redactor
}

// newEndpoint parses rawURL (https or http with a host). User info is
// removed and scrubbed from errors; the fragment is dropped.
func newEndpoint(name, rawURL string, hc *http.Client, secrets ...string) endpoint {
	ep := endpoint{name: name, hc: targetClient(hc), rd: redactor(secrets)}
	u, err := url.Parse(rawURL)
	if err != nil {
		// The parse error quotes the URL, which may hold user info.
		ep.err = fmt.Errorf("%s: invalid server URL", name)
		return ep
	}
	if u.User != nil {
		ep.rd = append(ep.rd, u.User.String())
		if p, ok := u.User.Password(); ok {
			ep.rd = append(ep.rd, p)
		}
		u.User = nil
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		ep.err = fmt.Errorf("%s: the server URL must start with https://", name)
		return ep
	}
	u.Fragment, u.RawFragment = "", ""
	ep.base = u
	return ep
}

// join returns the base URL with one more escaped path segment.
func (ep *endpoint) join(seg string) *url.URL {
	u := *ep.base
	u.RawQuery = ""
	p := strings.TrimSuffix(u.EscapedPath(), "/") + "/" + url.PathEscape(seg)
	u.RawPath = p
	u.Path, _ = url.PathUnescape(p)
	return &u
}

// post sends body to u and accepts any 2xx answer.
func (ep *endpoint) post(ctx context.Context, u *url.URL, contentType string, body []byte, hdr map[string]string) error {
	op := ep.name + " POST"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: invalid request", op)
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := ep.hc.Do(req)
	if err != nil {
		return ep.rd.transportError(op, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		drain(resp)
		return nil
	}
	return &StatusError{Op: op, Code: resp.StatusCode, Detail: ep.rd.detail(readError(resp))}
}

// String and GoString keep the secrets out of formatted values.
func (ep *endpoint) String() string {
	if ep.base == nil {
		return ep.name + " target (invalid URL)"
	}
	return ep.name + " target at " + ep.base.Host
}

func (ep *endpoint) GoString() string { return ep.String() }

// gotify posts to a Gotify server's /message with an application token.
type gotify struct {
	endpoint
	token    string
	priority int
}

// NewGotify returns a Gotify target: POST <url>/message with the
// application token in X-Gotify-Key and JSON title, message and priority. A
// priority <= 0 leaves the application's default. A nil hc uses a client
// with a 30-second timeout.
func NewGotify(rawURL, token string, priority int, hc *http.Client) Target {
	return &gotify{endpoint: newEndpoint("Gotify", rawURL, hc, token), token: token, priority: priority}
}

func (g *gotify) Send(ctx context.Context, e Event, _ time.Time) error {
	if g.err != nil {
		return g.err
	}
	body, err := json.Marshal(struct {
		Title    string `json:"title"`
		Message  string `json:"message"`
		Priority int    `json:"priority,omitempty"`
	}{e.Title, messageText(e), max(g.priority, 0)})
	if err != nil {
		return err
	}
	return g.post(ctx, g.join("message"), "application/json", body, map[string]string{"X-Gotify-Key": g.token})
}

// ntfy publishes to a topic on an ntfy server.
type ntfy struct {
	endpoint
	topic    string
	token    string
	priority int
}

// NewNtfy returns an ntfy target: POST <url>/<topic> with the message as
// the body and Title and Priority headers; a token is sent as
// "Authorization: Bearer". A priority outside 1 to 5 leaves the server's
// default. A nil hc uses a client with a 30-second timeout.
func NewNtfy(rawURL, topic, token string, priority int, hc *http.Client) Target {
	return &ntfy{endpoint: newEndpoint("ntfy", rawURL, hc, token), topic: topic, token: token, priority: priority}
}

func (n *ntfy) Send(ctx context.Context, e Event, _ time.Time) error {
	if n.err != nil {
		return n.err
	}
	if n.topic == "" {
		return errors.New("ntfy: no topic")
	}
	hdr := map[string]string{"Title": headerText(e.Title)}
	if n.priority >= 1 && n.priority <= 5 {
		hdr["Priority"] = strconv.Itoa(n.priority)
	}
	if n.token != "" {
		hdr["Authorization"] = "Bearer " + n.token
	}
	return n.post(ctx, n.join(n.topic), "text/plain; charset=utf-8", []byte(capBytes(messageText(e), ntfyMaxBody)), hdr)
}

// webhook posts the event as JSON to a URL.
type webhook struct {
	endpoint
	secret string
}

// NewWebhook returns a webhook target: POST to url with Content-Type
// application/json and the body {"event", "title", "message", "time"} (time
// in RFC 3339); a secret is sent as X-Allister-Secret. A nil hc uses a
// client with a 30-second timeout.
func NewWebhook(rawURL, secret string, hc *http.Client) Target {
	return &webhook{endpoint: newEndpoint("Webhook", rawURL, hc, secret), secret: secret}
}

func (w *webhook) Send(ctx context.Context, e Event, at time.Time) error {
	if w.err != nil {
		return w.err
	}
	body, err := json.Marshal(struct {
		Event   string `json:"event"`
		Title   string `json:"title"`
		Message string `json:"message"`
		Time    string `json:"time"`
	}{e.Type, e.Title, e.Message, at.Format(time.RFC3339)})
	if err != nil {
		return err
	}
	var hdr map[string]string
	if w.secret != "" {
		hdr = map[string]string{"X-Allister-Secret": w.secret}
	}
	return w.post(ctx, w.base, "application/json", body, hdr)
}

// messageText is the body for targets that need a non-empty message.
func messageText(e Event) string {
	if strings.TrimSpace(e.Message) == "" {
		return e.Title
	}
	return e.Message
}

// ntfyMaxBody is the longest message body ntfy accepts as plain text.
const ntfyMaxBody = 4096

// capBytes shortens s to at most max bytes on a rune boundary, ending with
// an ellipsis when it was cut.
func capBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	const ell = "…"
	cut := max - len(ell)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ell
}

// headerText makes text safe for a header: one line, and an RFC 2047
// encoded word when it is not plain ASCII.
func headerText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return mime.BEncoding.Encode("utf-8", strings.Join(strings.Fields(s), " "))
}

// targetClient copies hc (or a client with a 30-second timeout) and turns
// off redirects, so a secret header never follows to another host. A
// redirect is reported as its status.
func targetClient(hc *http.Client) *http.Client {
	if hc == nil {
		hc = defaultClient()
	}
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// defaultClient is a target's client when none is given: bounded connect and
// TLS waits and an overall sendTimeout.
func defaultClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 10 * time.Second
	return &http.Client{Transport: tr, Timeout: sendTimeout}
}

// StatusError is an unexpected HTTP answer from a target.
type StatusError struct {
	Op     string // e.g. "Gotify POST"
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

// The helpers below follow internal/autobackup's targets (error scrubbing
// for credentials); they are copied rather than shared to keep the two
// packages independent.

// errorBodyLimit bounds how much of an error response is read.
const errorBodyLimit = 4096

// maxDetail is the longest server message kept in an error, in characters.
const maxDetail = 200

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

// markupText returns the text of an HTML or XML body without its tags, or
// the body as it is when it is not markup.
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

// redactor removes secrets from text shown to the owner.
type redactor []string

// detail returns a cleaned server message, or "" when it looks like it
// echoes the request's credentials (some servers print the request headers).
func (rd redactor) detail(msg []byte) string {
	s := cleanBody(markupText(msg))
	lower := strings.ToLower(s)
	for _, bad := range []string{"authorization", "x-gotify-key", "x-allister-secret", "bearer"} {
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
