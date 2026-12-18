package autobackup

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSigV4KnownVector checks the signer against the AWS Signature Version 4
// test suite ("get-vanilla") and the S3 documentation's ListObjects example.
func TestSigV4KnownVector(t *testing.T) {
	cases := []struct {
		name, method, rawURL, access, secret, region, service, date, payload, want string
		amzSHA                                                                     bool
	}{
		{
			name: "get-vanilla", method: "GET", rawURL: "https://example.amazonaws.com/",
			access: "AKIDEXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
			region: "us-east-1", service: "service", date: "20150830T123600Z",
			payload: emptySHA256,
			want:    "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31",
		},
		{
			name: "s3-list-objects", method: "GET", rawURL: "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J",
			access: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
			region: "us-east-1", service: "s3", date: "20130524T000000Z",
			payload: emptySHA256, amzSHA: true,
			want: "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := http.NewRequest(c.method, c.rawURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			if c.amzSHA {
				req.Header.Set("X-Amz-Content-Sha256", c.payload)
			}
			at, err := time.Parse("20060102T150405Z", c.date)
			if err != nil {
				t.Fatal(err)
			}
			signV4(req, c.payload, c.access, c.secret, c.region, c.service, at)
			if got := req.Header.Get("Authorization"); got != c.want {
				t.Fatalf("Authorization\n got %s\nwant %s", got, c.want)
			}
			if got := req.Header.Get("X-Amz-Date"); got != c.date {
				t.Fatalf("X-Amz-Date = %q, want %q", got, c.date)
			}
		})
	}
}

func TestURIEncode(t *testing.T) {
	if got := uriEncode("/a b/ä~-_.!*", false); got != "/a%20b/%C3%A4~-_.%21%2A" {
		t.Fatalf("path: %q", got)
	}
	if got := uriEncode("a/b+c=", true); got != "a%2Fb%2Bc%3D" {
		t.Fatalf("query: %q", got)
	}
}

// ---- fake WebDAV server ----

type davServer struct {
	mu      sync.Mutex
	user    string
	pass    string
	root    string // folder path, ending in "/"
	files   map[string][]byte
	methods []string
	moves   []string // "src -> dst overwrite"
}

func newDAVServer(root string) *davServer {
	return &davServer{user: "alice", pass: "s3cret-pass", root: root, files: map[string][]byte{}}
}

func (d *davServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.methods = append(d.methods, r.Method)
	if u, p, ok := r.BasicAuth(); !ok || u != d.user || p != d.pass {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p := r.URL.Path
	switch r.Method {
	case http.MethodPut:
		if r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
			http.Error(w, "no length", http.StatusLengthRequired)
			return
		}
		b, _ := io.ReadAll(r.Body)
		d.files[p] = b
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		dst, err := url.Parse(r.Header.Get("Destination"))
		if err != nil || !dst.IsAbs() || dst.User != nil {
			http.Error(w, "bad destination", http.StatusBadRequest)
			return
		}
		b, ok := d.files[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		d.moves = append(d.moves, p+" -> "+dst.Path+" "+r.Header.Get("Overwrite"))
		if _, exists := d.files[dst.Path]; exists && r.Header.Get("Overwrite") != "T" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		delete(d.files, p)
		d.files[dst.Path] = b
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		if _, ok := d.files[p]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(d.files, p)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		if r.Header.Get("Depth") != "1" || strings.TrimSuffix(p, "/") != strings.TrimSuffix(d.root, "/") {
			http.Error(w, "unexpected propfind", http.StatusBadRequest)
			return
		}
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
		resp := func(href string, coll bool) {
			rt := "<d:resourcetype/>"
			if coll {
				rt = "<d:resourcetype><d:collection/></d:resourcetype>"
			}
			fmt.Fprintf(&b, `<d:response><d:href>%s</d:href><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, href, rt)
		}
		resp((&url.URL{Path: d.root}).EscapedPath(), true)
		resp((&url.URL{Path: d.root + "sub/"}).EscapedPath(), true)
		keys := make([]string, 0, len(d.files))
		for k := range d.files {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if path.Dir(k)+"/" != d.root {
				continue
			}
			href := (&url.URL{Path: k}).EscapedPath()
			if i%2 == 1 { // some servers answer absolute URLs
				href = "http://" + r.Host + href
			}
			resp(href, false)
		}
		b.WriteString(`</d:multistatus>`)
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, b.String())
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func TestWebDAVPutListDelete(t *testing.T) {
	for _, folder := range []string{"/dav/my backups/", "/dav/my backups"} {
		t.Run(folder, func(t *testing.T) {
			d := newDAVServer("/dav/my backups/")
			d.files["/dav/my backups/other file.txt"] = []byte("x")
			d.files["/dav/my backups/sub/nested.zip"] = []byte("x")
			d.files["/dav/elsewhere.zip"] = []byte("x")
			srv := httptest.NewServer(d)
			defer srv.Close()
			ctx := context.Background()
			tg := NewWebDAV(srv.URL+(&url.URL{Path: folder}).EscapedPath(), d.user, d.pass, srv.Client())

			name := "allister-backup-20261130-101500.zip"
			if err := tg.Put(ctx, name, strings.NewReader("hello"), 5); err != nil {
				t.Fatalf("Put: %v", err)
			}
			if got := string(d.files["/dav/my backups/"+name]); got != "hello" {
				t.Fatalf("stored %q", got)
			}
			if _, ok := d.files["/dav/my backups/"+name+".part"]; ok {
				t.Fatal(".part left behind")
			}
			if len(d.moves) != 1 || d.moves[0] != "/dav/my backups/"+name+".part -> /dav/my backups/"+name+" T" {
				t.Fatalf("moves = %q", d.moves)
			}
			// Overwrite an existing file.
			if err := tg.Put(ctx, name, strings.NewReader("again"), 5); err != nil {
				t.Fatalf("Put again: %v", err)
			}
			if err := tg.Put(ctx, "empty.zip", strings.NewReader(""), 0); err != nil {
				t.Fatalf("Put empty: %v", err)
			}
			names, err := tg.List(ctx)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			slices.Sort(names)
			want := []string{name, "empty.zip", "other file.txt"}
			if !slices.Equal(names, want) {
				t.Fatalf("List = %q, want %q", names, want)
			}
			if err := tg.Delete(ctx, name); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if _, ok := d.files["/dav/my backups/"+name]; ok {
				t.Fatal("not deleted")
			}
			// Deleting what is already gone is not an error (retention).
			if err := tg.Delete(ctx, name); err != nil {
				t.Fatalf("Delete again: %v", err)
			}
			if err := TestTarget(ctx, tg); err != nil {
				t.Fatalf("TestTarget: %v", err)
			}
			for k := range d.files {
				if strings.Contains(k, "allister-test-") {
					t.Fatalf("test file left: %s", k)
				}
			}
		})
	}
}

func TestTargetsRefuseBadNames(t *testing.T) {
	targets := map[string]Target{
		"webdav": NewWebDAV("https://dav.invalid/f/", "u", "p", nil),
		"s3":     NewS3("https://s3.invalid", "us-east-1", "b", "", "a", "s", true, nil),
	}
	for tn, tg := range targets {
		for _, n := range []string{"", "a/b.zip", "..", "../x.zip", "a..b", ".", "a\\b", "a\nb"} {
			if err := tg.Put(context.Background(), n, strings.NewReader(""), 0); err == nil {
				t.Errorf("%s Put(%q) accepted", tn, n)
			}
			if err := tg.Delete(context.Background(), n); err == nil {
				t.Errorf("%s Delete(%q) accepted", tn, n)
			}
		}
	}
}

func TestWebDAVMoveFailureRemovesPart(t *testing.T) {
	d := newDAVServer("/f/")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "MOVE" {
			w.WriteHeader(http.StatusInsufficientStorage)
			return
		}
		d.ServeHTTP(w, r)
	}))
	defer srv.Close()
	tg := NewWebDAV(srv.URL+"/f/", d.user, d.pass, nil)
	err := tg.Put(context.Background(), "x.zip", strings.NewReader("abc"), 3)
	if err == nil || !strings.Contains(err.Error(), "507") {
		t.Fatalf("err = %v", err)
	}
	if len(d.files) != 0 {
		t.Fatalf("files left: %v", d.files)
	}
}

// ---- fake S3 server ----

type s3Server struct {
	mu        sync.Mutex
	bucket    string
	pathStyle bool
	access    string
	secret    string
	region    string
	objects   map[string][]byte
	pageSize  int
	pages     int
	hostSeen  []string
}

func (s *s3Server) fail(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, http.StatusText(code), msg)
}

// verify recomputes the signature with the signer over the received request.
func (s *s3Server) verify(r *http.Request) error {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+s.access+"/") {
		return errors.New("bad credential scope")
	}
	if !strings.Contains(auth, "SignedHeaders=host;x-amz-content-sha256;x-amz-date,") {
		return errors.New("bad signed headers: " + auth)
	}
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		return err
	}
	u := &url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	chk, _ := http.NewRequest(r.Method, u.String(), nil)
	chk.Header.Set("X-Amz-Content-Sha256", r.Header.Get("X-Amz-Content-Sha256"))
	signV4(chk, r.Header.Get("X-Amz-Content-Sha256"), s.access, s.secret, s.region, "s3", at)
	if chk.Header.Get("Authorization") != auth {
		return errors.New("signature mismatch")
	}
	return nil
}

func (s *s3Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostSeen = append(s.hostSeen, r.Host)
	if err := s.verify(r); err != nil {
		s.fail(w, http.StatusForbidden, err.Error())
		return
	}
	var key string
	if s.pathStyle {
		rest, ok := strings.CutPrefix(r.URL.Path, "/"+s.bucket)
		if !ok {
			s.fail(w, http.StatusNotFound, "no such bucket")
			return
		}
		key = strings.TrimPrefix(rest, "/")
	} else {
		if !strings.HasPrefix(r.Host, s.bucket+".") {
			s.fail(w, http.StatusNotFound, "no such bucket")
			return
		}
		key = strings.TrimPrefix(r.URL.Path, "/")
	}
	switch {
	case r.Method == http.MethodPut && key != "":
		if r.Header.Get("X-Amz-Content-Sha256") != "UNSIGNED-PAYLOAD" || r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
			s.fail(w, http.StatusBadRequest, "bad put")
			return
		}
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) != r.ContentLength {
			s.fail(w, http.StatusBadRequest, "short body")
			return
		}
		s.objects[key] = b
	case r.Method == http.MethodDelete && key != "":
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && key == "":
		q := r.URL.Query()
		if q.Get("list-type") != "2" || q.Get("delimiter") != "/" {
			s.fail(w, http.StatusBadRequest, "bad list")
			return
		}
		s.pages++
		prefix := q.Get("prefix")
		var keys []string
		for k := range s.objects {
			if strings.HasPrefix(k, prefix) && !strings.Contains(strings.TrimPrefix(k, prefix), "/") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		start := 0
		if tok := q.Get("continuation-token"); tok != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(tok, "tok/"))
			if err != nil {
				s.fail(w, http.StatusBadRequest, "bad token")
				return
			}
			start = n
		}
		end := min(start+s.pageSize, len(keys))
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
		for _, k := range keys[start:end] {
			fmt.Fprintf(&b, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", xmlEscape(k), len(s.objects[k]))
		}
		b.WriteString("<CommonPrefixes><Prefix>" + xmlEscape(prefix) + "sub/</Prefix></CommonPrefixes>")
		if end < len(keys) {
			fmt.Fprintf(&b, "<IsTruncated>true</IsTruncated><NextContinuationToken>tok/%d</NextContinuationToken>", end)
		} else {
			b.WriteString("<IsTruncated>false</IsTruncated>")
		}
		b.WriteString("</ListBucketResult>")
		_, _ = io.WriteString(w, b.String())
	default:
		s.fail(w, http.StatusMethodNotAllowed, "unexpected")
	}
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// dialTo returns a client that connects every request to addr, whatever the
// host name (for virtual-hosted bucket names).
func dialTo(addr string) *http.Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	return &http.Client{Transport: tr}
}

func TestS3PutListDelete(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pathStyle bool
		prefix    string
		keyPrefix string
	}{
		{"path-style", true, "/allister/backups/", "allister/backups/"},
		{"virtual-hosted", false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &s3Server{bucket: "my-bucket", pathStyle: tc.pathStyle, access: "AKIDTEST", secret: "very/secret+key", region: "eu-central-1", objects: map[string][]byte{}, pageSize: 2}
			srv := httptest.NewServer(s)
			defer srv.Close()
			addr := strings.TrimPrefix(srv.URL, "http://")
			_, port, _ := net.SplitHostPort(addr)
			endpoint := srv.URL
			if !tc.pathStyle {
				endpoint = "http://s3.example.test:" + port
			}
			tg := NewS3(endpoint, s.region, s.bucket, tc.prefix, s.access, s.secret, tc.pathStyle, dialTo(addr))
			ctx := context.Background()

			s.objects[tc.keyPrefix+"foreign.txt"] = []byte("f")
			s.objects[tc.keyPrefix+"sub/nested.zip"] = []byte("n")
			s.objects["zzz-outside/x.zip"] = []byte("o")
			names := []string{"allister-backup-20261130-101500.zip", "allister-backup-20261201-101500.zip.enc", "allister-backup-20261202-101500.zip"}
			for i, n := range names {
				body := strings.Repeat("b", i+1)
				if err := tg.Put(ctx, n, strings.NewReader(body), int64(len(body))); err != nil {
					t.Fatalf("Put %s: %v", n, err)
				}
				if got := string(s.objects[tc.keyPrefix+n]); got != body {
					t.Fatalf("stored %q", got)
				}
			}
			got, err := tg.List(ctx)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			slices.Sort(got)
			want := append(slices.Clone(names), "foreign.txt")
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("List = %q, want %q", got, want)
			}
			if s.pages < 2 {
				t.Fatalf("pagination not exercised: %d pages", s.pages)
			}
			if err := tg.Delete(ctx, names[0]); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if _, ok := s.objects[tc.keyPrefix+names[0]]; ok {
				t.Fatal("not deleted")
			}
			if err := TestTarget(ctx, tg); err != nil {
				t.Fatalf("TestTarget: %v", err)
			}
			for k := range s.objects {
				if strings.Contains(k, "allister-test-") {
					t.Fatalf("test file left: %s", k)
				}
			}
			for _, h := range s.hostSeen {
				if tc.pathStyle == strings.HasPrefix(h, s.bucket+".") {
					t.Fatalf("host %q for path style %v", h, tc.pathStyle)
				}
			}
		})
	}
}

func TestTargetErrorsHideSecrets(t *testing.T) {
	const pass = "dav-Pa55word"
	const secret = "s3-Secret/Key+123"
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusBadRequest} {
		echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			var b strings.Builder
			_ = r.Header.Write(&b)
			b.WriteString("\x00\x1b[31m user=" + r.URL.User.String() + " pass=" + pass + " secret=" + secret)
			_, _ = io.WriteString(w, b.String())
		}))
		u, _ := url.Parse(echo.URL)
		u.User = url.UserPassword("urluser", "url-Pa55")
		u.Path = "/folder/"
		ctx := context.Background()
		targets := map[string]Target{
			"webdav":         NewWebDAV(echo.URL+"/folder/", "alice", pass, nil),
			"webdav-urluser": NewWebDAV(u.String(), "alice", pass, nil),
			"s3":             NewS3(echo.URL, "us-east-1", "bucket", "p", "AKIDTEST", secret, true, nil),
		}
		for tn, tg := range targets {
			errs := []error{
				tg.Put(ctx, "x.zip", strings.NewReader("abc"), 3),
				tg.Delete(ctx, "x.zip"),
				TestTarget(ctx, tg),
			}
			_, lerr := tg.List(ctx)
			errs = append(errs, lerr)
			for i, err := range errs {
				if err == nil {
					t.Fatalf("%d %s #%d: no error", code, tn, i)
				}
				msg := err.Error()
				basic := base64.StdEncoding.EncodeToString([]byte("alice:" + pass))
				for _, bad := range []string{pass, secret, "url-Pa55", "urluser", basic, "Authorization", "authorization", "Signature=", "\x00", "\x1b"} {
					if strings.Contains(msg, bad) {
						t.Errorf("%d %s #%d: error leaks %q: %s", code, tn, i, bad, msg)
					}
				}
				if len(msg) > 400 {
					t.Errorf("%d %s #%d: error too long (%d): %s", code, tn, i, len(msg), msg)
				}
				if (code == 401 || code == 403) && !strings.Contains(msg, "access denied") {
					t.Errorf("%d %s #%d: no access denied: %s", code, tn, i, msg)
				}
				if !strings.Contains(msg, strconv.Itoa(code)) {
					t.Errorf("%d %s #%d: no status: %s", code, tn, i, msg)
				}
			}
		}
		echo.Close()
	}
}

func TestCleanBody(t *testing.T) {
	long := strings.Repeat("é", 300)
	got := cleanBody([]byte("a\x00b\r\n\tc " + long))
	if strings.ContainsAny(got, "\x00\r\n\t") {
		t.Fatalf("control characters kept: %q", got)
	}
	if n := len([]rune(got)); n > 200 {
		t.Fatalf("not cut: %d runes", n)
	}
	if !strings.HasPrefix(got, "ab c é") {
		t.Fatalf("got %q", got)
	}
}

func TestDefaultClientHasNoOverallTimeout(t *testing.T) {
	c := defaultClient()
	if c.Timeout != 0 {
		t.Fatalf("overall timeout %v would cut long uploads", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout == 0 || tr.TLSHandshakeTimeout == 0 {
		t.Fatalf("transport lacks timeouts: %#v", c.Transport)
	}
}

func TestErrorDetailShowsTextOfMarkup(t *testing.T) {
	rd := redactor{"hunter22", "p"}
	cases := map[string]string{
		`<?xml version="1.0"?><d:error xmlns:d="DAV:" xmlns:s="http://sabredav.org/ns"><s:exception>Sabre\DAV\Exception\NotFound</s:exception><s:message>File not found</s:message></d:error>`: `Sabre\DAV\Exception\NotFound File not found`,
		`<html><head><title>502 Bad Gateway</title><style>b{}</style></head><body><center><h1>502 Bad Gateway</h1></center><hr><center>nginx</center></body></html>`:                           "502 Bad Gateway 502 Bad Gateway nginx",
		"plain text with hunter22 inside and a p": "plain text with [hidden] inside and a p",
	}
	for in, want := range cases {
		if got := rd.detail([]byte(in)); got != want {
			t.Errorf("detail(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestWebDAVListKeepsOnlyFilesInsideFolder feeds the client a canned
// multistatus with entries it must drop: the folder itself, nested files,
// siblings outside the folder and collections without a trailing slash.
func TestWebDAVListKeepsOnlyFilesInsideFolder(t *testing.T) {
	const body = `<?xml version="1.0"?>
<d:multistatus xmlns:d="DAV:">
 <d:response><d:href>/dav/my%20backups/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
 <d:response><d:href>/dav/my%20backups/keep.zip</d:href><d:propstat><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
 <d:response><d:href>/dav/my%20backups/sub/nested.zip</d:href><d:propstat><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
 <d:response><d:href>/dav/elsewhere.zip</d:href><d:propstat><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
 <d:response><d:href>/dav/my%20backups/folder-no-slash</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
 <d:response><d:href>https://host.example/dav/my%20backups/a%20b.zip</d:href><d:propstat><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>
</d:multistatus>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	names, err := NewWebDAV(srv.URL+"/dav/my%20backups", "u", "p", nil).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	if want := []string{"a b.zip", "keep.zip"}; !slices.Equal(names, want) {
		t.Fatalf("List = %q, want %q", names, want)
	}
}

// AWS Signature V4 sorts the query by encoded name, then by value; sorting
// the joined "name=value" strings would put "a-b=" before "a=".
func TestCanonicalQuerySortsByNameThenValue(t *testing.T) {
	q := url.Values{"a-b": {"1"}, "a": {"z", "y"}, "list-type": {"2"}, "prefix": {"x y"}}
	want := "a=y&a=z&a-b=1&list-type=2&prefix=x%20y"
	if got := canonicalQuery(q); got != want {
		t.Fatalf("canonicalQuery = %q, want %q", got, want)
	}
}
