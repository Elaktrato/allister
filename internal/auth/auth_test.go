package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHashAndCheck(t *testing.T) {
	enc, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "pbkdf2-sha256$600000$") || strings.Count(enc, "$") != 3 {
		t.Fatalf("encoding = %q", enc)
	}
	if !CheckPassword(enc, "correct horse") {
		t.Error("round trip failed")
	}
	if CheckPassword(enc, "wrong") {
		t.Error("wrong password accepted")
	}
	parts := strings.Split(enc, "$")
	for name, bad := range map[string]string{
		"empty":      "",
		"garbage":    "nope",
		"algorithm":  "md5$600000$" + parts[2] + "$" + parts[3],
		"iterations": "pbkdf2-sha256$1$" + parts[2] + "$" + parts[3],
		"count":      "pbkdf2-sha256$abc$" + parts[2] + "$" + parts[3],
		"hash":       parts[0] + "$600000$" + parts[2] + "$AAAA",
		"salt":       parts[0] + "$600000$!!$" + parts[3],
		"fields":     enc + "$x",
	} {
		if CheckPassword(bad, "correct horse") {
			t.Errorf("%s: tampered encoding accepted", name)
		}
	}
	other, _ := HashPassword("correct horse")
	if other == enc {
		t.Error("salt not random")
	}
}

func TestTokens(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		plain, hash, err := NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if len(plain) != 43 || strings.ContainsAny(plain, "+/=") {
			t.Fatalf("plain = %q", plain)
		}
		if len(hash) != 64 || hash == plain {
			t.Fatalf("hash = %q", hash)
		}
		if HashToken(plain) != hash {
			t.Fatal("hash not stable")
		}
		if seen[plain] {
			t.Fatal("duplicate token")
		}
		seen[plain] = true
	}
}

func TestThrottle(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	th := NewThrottle(5, 15*time.Minute, func() time.Time { return now })
	if th.Wait("1.1.1.1") != 0 {
		t.Fatal("fresh address must not wait")
	}
	for i := 0; i < 4; i++ {
		th.Fail("1.1.1.1")
	}
	if th.Wait("1.1.1.1") != 0 {
		t.Fatal("4 failures must not block")
	}
	th.Fail("1.1.1.1")
	if w := th.Wait("1.1.1.1"); w < 14*time.Minute || w > 15*time.Minute {
		t.Fatalf("wait = %v", w)
	}
	if th.Wait("2.2.2.2") != 0 {
		t.Error("other address affected")
	}
	now = now.Add(15*time.Minute + time.Second)
	if th.Wait("1.1.1.1") != 0 {
		t.Error("window passed but still waiting")
	}
	for i := 0; i < 5; i++ {
		th.Fail("1.1.1.1")
	}
	if th.Wait("1.1.1.1") == 0 {
		t.Fatal("expected block")
	}
	th.Reset("1.1.1.1")
	if th.Wait("1.1.1.1") != 0 {
		t.Error("success must reset")
	}
}

func req(remote string, hdr ...string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = remote
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	return r
}

func TestParseTrustedProxies(t *testing.T) {
	p, err := ParseTrustedProxies(" 10.0.0.0/8, 192.168.1.5 ,::1,")
	if err != nil || len(p) != 3 {
		t.Fatalf("p=%v err=%v", p, err)
	}
	if p[1].String() != "192.168.1.5/32" || p[2].String() != "::1/128" {
		t.Errorf("prefixes = %v", p)
	}
	if p, err := ParseTrustedProxies(""); err != nil || len(p) != 0 {
		t.Errorf("empty: %v %v", p, err)
	}
	for _, bad := range []string{"nope", "10.0.0.0/33", "1.2.3.4,xyz", "10.0.0.1/"} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestClientAddr(t *testing.T) {
	trusted, _ := ParseTrustedProxies("10.0.0.0/8,fd00::/8")
	cases := []struct {
		name string
		r    *http.Request
		want string
	}{
		{"direct", req("203.0.113.9:5555"), "203.0.113.9"},
		{"untrusted xff ignored", req("203.0.113.9:5555", "X-Forwarded-For", "1.2.3.4"), "203.0.113.9"},
		{"trusted first hop", req("10.1.2.3:80", "X-Forwarded-For", "198.51.100.7, 10.1.2.3"), "198.51.100.7"},
		{"trusted no xff", req("10.1.2.3:80"), "10.1.2.3"},
		{"trusted bad xff", req("10.1.2.3:80", "X-Forwarded-For", "garbage"), "10.1.2.3"},
		{"ipv6 direct", req("[2001:db8::1]:443"), "2001:db8::1"},
		{"ipv6 trusted proxy", req("[fd00::2]:443", "X-Forwarded-For", "2001:db8::7"), "2001:db8::7"},
		{"ipv4 mapped", req("[::ffff:10.0.0.4]:80", "X-Forwarded-For", "198.51.100.1"), "198.51.100.1"},
	}
	for _, c := range cases {
		if got := ClientAddr(c.r, trusted); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	if got := ClientAddr(req("10.1.2.3:80", "X-Forwarded-For", "9.9.9.9"), nil); got != "10.1.2.3" {
		t.Errorf("no trusted list: %q", got)
	}
}

func TestForwardedUntrusted(t *testing.T) {
	trusted, _ := ParseTrustedProxies("10.0.0.1")
	if ForwardedUntrusted(req("1.1.1.1:1"), trusted) {
		t.Error("no forwarded header")
	}
	if !ForwardedUntrusted(req("1.1.1.1:1", "X-Forwarded-For", "2.2.2.2"), trusted) {
		t.Error("untrusted XFF not flagged")
	}
	if !ForwardedUntrusted(req("1.1.1.1:1", "X-Forwarded-Proto", "https"), nil) {
		t.Error("untrusted proto not flagged")
	}
	if ForwardedUntrusted(req("10.0.0.1:1", "X-Forwarded-For", "2.2.2.2"), trusted) {
		t.Error("trusted proxy flagged")
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"":               "/",
		"/":              "/",
		"/anime":         "/anime",
		"/anime?q=a&p=2": "/anime?q=a&p=2",
		"//evil":         "/",
		"/\\evil":        "/",
		"https://evil":   "/",
		"evil":           "/",
		"/login":         "/",
		"/login?next=/x": "/",
		"/loginx":        "/loginx",
		"/a\nb":          "/",
		"/a\\b":          "/",
		"javascript:x":   "/",
	} {
		if got := SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", in, got, want)
		}
	}
}
