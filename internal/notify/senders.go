package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/httperr"
)

// endpoint is the common part of the three targets: one URL, a client that
// never follows redirects and the secrets to keep out of errors.
type endpoint struct {
	name string // "Gotify", "ntfy", "Webhook"
	base *url.URL
	err  error // a bad URL, reported by Send
	hc   *http.Client
	rd   httperr.Redactor
}

// credentialMarkers show that a server message echoes the request's
// credentials (see httperr.Redactor).
var credentialMarkers = []string{"authorization", "x-gotify-key", "x-allister-secret", "bearer"}

// newEndpoint parses rawURL (https or http with a host). User info is
// removed and scrubbed from errors; the fragment is dropped.
func newEndpoint(name, rawURL string, hc *http.Client, secrets ...string) endpoint {
	ep := endpoint{name: name, hc: targetClient(hc), rd: httperr.Redactor{Secrets: secrets, Markers: credentialMarkers}}
	u, err := url.Parse(rawURL)
	if err != nil {
		// The parse error quotes the URL, which may hold user info.
		ep.err = fmt.Errorf("%s: invalid server URL", name)
		return ep
	}
	if u.User != nil {
		ep.rd.Secrets = append(ep.rd.Secrets, u.User.String())
		if p, ok := u.User.Password(); ok {
			ep.rd.Secrets = append(ep.rd.Secrets, p)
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
		return ep.rd.TransportError(op, err)
	}
	defer resp.Body.Close() // Drain and ReadError close it already; a second Close is a no-op
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		httperr.Drain(resp)
		return nil
	}
	return &StatusError{Op: op, Code: resp.StatusCode, Detail: ep.rd.Detail(httperr.ReadError(resp))}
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

// capBytes shortens s to at most limit bytes on a rune boundary, ending with
// an ellipsis when it was cut.
func capBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const ell = "…"
	cut := limit - len(ell)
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
