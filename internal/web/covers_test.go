package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/allister/allister/internal/settings"
)

func coversServer(t *testing.T, coversDir string) http.Handler {
	t.Helper()
	_, _, d := newTestServer(t)
	return NewServer(Deps{Settings: settings.New(d), CoversDir: coversDir})
}

func serve(h http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestCoversServedWithCacheHeader(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "covers")
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "abc.jpg"), []byte("jpegdata"), 0o644)
	os.WriteFile(filepath.Join(root, "secret.txt"), []byte("secret"), 0o644)
	h := coversServer(t, dir)

	rec := serve(h, "/covers/abc.jpg")
	if rec.Code != 200 || rec.Body.String() != "jpegdata" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if v := rec.Header().Get("X-Content-Type-Options"); v != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", v)
	}
	if v := serve(h, "/covers/missing.jpg").Header().Get("X-Content-Type-Options"); v != "nosniff" {
		t.Fatalf("404: X-Content-Type-Options = %q", v)
	}
	for _, p := range []string{"/covers/", "/covers", "/covers/sub", "/covers/sub/", "/covers/missing.jpg",
		"/covers/../secret.txt", "/covers/%2e%2e/secret.txt", "/covers/..%2fsecret.txt",
		"/covers/%2e%2e%2fsecret.txt", "/covers/sub/../../secret.txt", "/covers//secret.txt"} {
		rec := serve(h, p)
		// The mux answers a redirect to the cleaned path (301 before Go 1.27,
		// 307 since); following it must end in 404.
		for i := 0; i < 3 && (rec.Code == http.StatusMovedPermanently ||
			rec.Code == http.StatusTemporaryRedirect); i++ {
			rec = serve(h, rec.Header().Get("Location"))
		}
		if rec.Code != http.StatusNotFound || rec.Body.String() == "secret" {
			t.Errorf("%s: got %d %q", p, rec.Code, rec.Body.String())
		}
	}
}

func TestCoversRouteAbsentWithoutDir(t *testing.T) {
	h := coversServer(t, "")
	if rec := serve(h, "/covers/abc.jpg"); rec.Code != http.StatusNotFound {
		t.Fatalf("got %d", rec.Code)
	}
}

// The share card embeds a local cover by its content: an AVIF file is
// recognised by its file type box, not its name, and a non-image named .avif
// is left out.
func TestCoverDataURISniffsAVIF(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.avif"), []byte("\x00\x00\x00\x0cftypavif"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.avif"), []byte("<svg/>"), 0o644)
	os.WriteFile(filepath.Join(dir, "c.jpg"), []byte("\x00\x00\x00\x0cftypavif"), 0o644)
	s := &server{deps: Deps{CoversDir: dir}}
	for name, want := range map[string]string{
		"a.avif": "data:image/avif;base64,",
		"c.jpg":  "data:image/avif;base64,",
		"b.avif": "",
	} {
		got := s.coverDataURI(name)
		if (want == "") != (got == "") || len(got) < len(want) || got[:len(want)] != want {
			t.Errorf("%s: %.40q, want prefix %q", name, got, want)
		}
	}
}
