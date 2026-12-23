package autobackup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/httperr"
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

// credentialMarkers show that a server message echoes the request's
// credentials (see httperr.Redactor).
var credentialMarkers = []string{"authorization", "signature=", "credential="}

// newRedactor removes the secrets (and the request's credentials) from the
// messages of a target.
func newRedactor(secrets ...string) httperr.Redactor {
	return httperr.Redactor{Secrets: secrets, Markers: credentialMarkers}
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

// drain reads and discards the rest of a body so the connection is reused,
// and closes it. It is httperr.Drain, kept in this package so the bodyclose
// linter sees the Close of the responses s3Target.send hands back.
func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}
