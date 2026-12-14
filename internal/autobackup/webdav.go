package autobackup

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/allister/allister/internal/httperr"
)

// webDAV is a folder on a WebDAV server (Nextcloud, ownCloud, Synology,
// Hetzner Storage Box, ...), reached with basic authentication.
type webDAV struct {
	base     *url.URL // the folder, path ending in "/", no user info
	baseErr  error
	user     string
	password string
	hc       *http.Client
	rd       httperr.Redactor
}

// NewWebDAV returns the WebDAV folder at rawURL (with or without a trailing
// slash). User info in the URL is ignored: the user and password are given
// separately. A nil hc uses a client with connect, TLS and response-header
// timeouts but no overall one.
func NewWebDAV(rawURL, user, password string, hc *http.Client) Target {
	w := &webDAV{user: user, password: password, hc: targetClient(hc)}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
	w.rd = newRedactor(password, basic)
	u, err := url.Parse(rawURL)
	switch {
	case err != nil:
		// The parse error quotes the URL, which may hold user info.
		w.baseErr = fmt.Errorf("WebDAV: invalid folder URL")
		return w
	case u.User != nil:
		w.rd.Secrets = append(w.rd.Secrets, u.User.String())
		if p, ok := u.User.Password(); ok {
			w.rd.Secrets = append(w.rd.Secrets, p)
		}
		u.User = nil
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		w.baseErr = fmt.Errorf("WebDAV: the folder URL must start with https://")
		return w
	}
	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
	if !strings.HasSuffix(u.Path, "/") {
		esc := u.EscapedPath() + "/"
		u.Path += "/"
		u.RawPath = esc
	}
	w.base = u
	return w
}

// fileURL is the URL of name inside the folder.
func (w *webDAV) fileURL(name string) *url.URL {
	u := *w.base
	u.RawPath = w.base.EscapedPath() + url.PathEscape(name)
	u.Path = w.base.Path + name
	return &u
}

// do sends one request with basic authentication.
func (w *webDAV) do(ctx context.Context, method string, u *url.URL, body io.ReadCloser, size int64, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("WebDAV %s: invalid request", method)
	}
	if body != nil {
		req.Body, req.ContentLength = body, size
	}
	req.SetBasicAuth(w.user, w.password)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return w.hc.Do(req)
}

// call sends a request and returns nil when the status is one of ok; the
// response body is always consumed.
func (w *webDAV) call(ctx context.Context, op, method string, u *url.URL, body io.ReadCloser, size int64, hdr map[string]string, ok ...int) error {
	resp, err := w.do(ctx, method, u, body, size, hdr)
	if err != nil {
		return w.rd.TransportError(op, err)
	}
	for _, c := range ok {
		if resp.StatusCode == c {
			httperr.Drain(resp)
			return nil
		}
	}
	return w.statusError(op, resp)
}

func (w *webDAV) statusError(op string, resp *http.Response) error {
	e := &StatusError{Op: op, Code: resp.StatusCode}
	body := httperr.ReadError(resp)
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		e.Detail = "check the user name and password and the folder's permissions"
	case http.StatusNotFound, http.StatusConflict:
		e.Detail = "does the folder exist?"
	default:
		e.Detail = w.rd.Detail(body)
	}
	return e
}

func (w *webDAV) Put(ctx context.Context, name string, r io.Reader, size int64) error {
	if err := checkName(name); err != nil {
		return err
	}
	if w.baseErr != nil {
		return w.baseErr
	}
	part := name + ".part"
	partURL := w.fileURL(part)
	body, n := requestBody(r, size)
	if err := w.call(ctx, "WebDAV PUT "+part, http.MethodPut, partURL, body, n, nil,
		http.StatusOK, http.StatusCreated, http.StatusNoContent); err != nil {
		bestEffortDelete(ctx, w.Delete, part)
		return err
	}
	hdr := map[string]string{"Destination": w.fileURL(name).String(), "Overwrite": "T"}
	if err := w.call(ctx, "WebDAV MOVE "+part, "MOVE", partURL, nil, 0, hdr,
		http.StatusCreated, http.StatusNoContent); err != nil {
		bestEffortDelete(ctx, w.Delete, part)
		return err
	}
	return nil
}

func (w *webDAV) Delete(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if w.baseErr != nil {
		return w.baseErr
	}
	resp, err := w.do(ctx, http.MethodDelete, w.fileURL(name), nil, 0, nil)
	if err != nil {
		return w.rd.TransportError("WebDAV DELETE "+name, err)
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound:
		httperr.Drain(resp)
		return nil
	}
	return w.statusError("WebDAV DELETE "+name, resp)
}

// propfindBody asks only for the resource type.
const propfindBody = `<?xml version="1.0" encoding="utf-8"?>` +
	`<d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/></d:prop></d:propfind>`

// listLimit bounds a PROPFIND answer (a folder of thousands of files is a
// few MiB).
const listLimit = 32 << 20

type davMultistatus struct {
	Responses []struct {
		Href      string `xml:"DAV: href"`
		Propstats []struct {
			Collection *struct{} `xml:"DAV: prop>resourcetype>collection"`
		} `xml:"DAV: propstat"`
	} `xml:"DAV: response"`
}

func (w *webDAV) List(ctx context.Context) ([]string, error) {
	if w.baseErr != nil {
		return nil, w.baseErr
	}
	const op = "WebDAV PROPFIND"
	hdr := map[string]string{"Depth": "1", "Content-Type": "application/xml; charset=utf-8"}
	resp, err := w.do(ctx, "PROPFIND", w.base, io.NopCloser(strings.NewReader(propfindBody)), int64(len(propfindBody)), hdr)
	if err != nil {
		return nil, w.rd.TransportError(op, err)
	}
	if resp.StatusCode != http.StatusMultiStatus {
		return nil, w.statusError(op, resp)
	}
	defer httperr.Drain(resp)
	var ms davMultistatus
	if err := xml.NewDecoder(io.LimitReader(resp.Body, listLimit)).Decode(&ms); err != nil {
		return nil, fmt.Errorf("%s: the server's answer could not be read", op)
	}
	folder := path.Clean(w.base.Path)
	var names []string
	for _, r := range ms.Responses {
		href, err := url.Parse(strings.TrimSpace(r.Href))
		if err != nil || href.Path == "" || strings.HasSuffix(href.Path, "/") {
			continue
		}
		collection := false
		for _, ps := range r.Propstats {
			collection = collection || ps.Collection != nil
		}
		p := path.Clean(href.Path)
		if collection || path.Dir(p) != folder {
			continue
		}
		names = append(names, path.Base(p))
	}
	return names, nil
}
