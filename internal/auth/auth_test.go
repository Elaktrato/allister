package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	if _, err := HashPassword("short"); err == nil {
		t.Error("short password accepted")
	}
	if _, err := HashPassword(strings.Repeat("x", 1025)); err == nil {
		t.Error("overlong password accepted")
	}
	if CheckPassword(enc, strings.Repeat("x", 1025)) {
		t.Error("overlong check accepted")
	}
	if CheckPassword(enc, "") {
		t.Error("empty password accepted")
	}
	for _, it := range []string{"99999", "10000001"} {
		if CheckPassword(parts[0]+"$"+it+"$"+parts[2]+"$"+parts[3], "correct horse") {
			t.Errorf("iterations %s accepted", it)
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
	if p, err := ParseTrustedProxies("::ffff:10.0.0.0/104"); err != nil || len(p) != 1 || p[0].String() != "10.0.0.0/8" {
		t.Errorf("mapped prefix: %v %v", p, err)
	}
	if p, err := ParseTrustedProxies(""); err != nil || len(p) != 0 {
		t.Errorf("empty: %v %v", p, err)
	}
	for _, bad := range []string{"0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96", "nope", "10.0.0.0/33", "1.2.3.4,xyz", "10.0.0.1/"} {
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
		{"spoofed left hop", req("10.1.2.3:80", "X-Forwarded-For", "6.6.6.6, 198.51.100.7"), "198.51.100.7"},
		{"two trusted hops", req("10.1.2.3:80", "X-Forwarded-For", "198.51.100.7, 10.9.9.9"), "198.51.100.7"},
		{"all trusted leftmost", req("10.1.2.3:80", "X-Forwarded-For", "10.5.5.5, 10.9.9.9"), "10.5.5.5"},
		{"multiple lines", func() *http.Request {
			r := req("10.1.2.3:80")
			r.Header.Add("X-Forwarded-For", "6.6.6.6")
			r.Header.Add("X-Forwarded-For", "198.51.100.7, 10.9.9.9")
			return r
		}(), "198.51.100.7"},
		{"garbage stops", req("10.1.2.3:80", "X-Forwarded-For", "6.6.6.6, junk, 10.9.9.9"), "10.9.9.9"},
		{"v4 port", req("10.1.2.3:80", "X-Forwarded-For", "198.51.100.7:4711"), "198.51.100.7"},
		{"v6 port", req("10.1.2.3:80", "X-Forwarded-For", "[2001:db8::7]:80"), "2001:db8::7"},
		{"v6 bracket", req("10.1.2.3:80", "X-Forwarded-For", "[2001:db8::7]"), "2001:db8::7"},
		{"zone", req("10.1.2.3:80", "X-Forwarded-For", "fe80::1%eth0"), "fe80::1"},
		{"conn zone", req("[fe80::1%eth0]:80"), "fe80::1"},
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

func TestThrottleMemory(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	th := NewThrottle(3, 15*time.Minute, func() time.Time { return now })
	for i := 0; i < 20; i++ {
		th.Fail(fmt.Sprintf("10.0.0.%d", i))
	}
	for i := 0; i < 10; i++ {
		th.Fail("9.9.9.9")
	}
	if n := len(th.fails["9.9.9.9"]); n != 3 {
		t.Errorf("list not capped: %d", n)
	}
	now = now.Add(16 * time.Minute)
	th.Wait("anyone")
	if len(th.fails) != 0 {
		t.Errorf("expired entries kept: %d", len(th.fails))
	}
	// key cap, evicting the oldest last failure
	for i := 0; i < maxKeys+5; i++ {
		now = now.Add(time.Millisecond)
		th.Fail(fmt.Sprintf("k%d", i))
	}
	if len(th.fails) > maxKeys {
		t.Errorf("keys = %d", len(th.fails))
	}
	if _, ok := th.fails["k0"]; ok {
		t.Error("oldest entry not evicted")
	}
	if _, ok := th.fails[fmt.Sprintf("k%d", maxKeys+4)]; !ok {
		t.Error("newest entry missing")
	}
	if NewThrottle(0, time.Minute, nil).max != 1 {
		t.Error("max not clamped")
	}
}

func TestThrottleIPv6Prefix(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	th := NewThrottle(2, time.Minute, func() time.Time { return now })
	th.Fail("2001:db8:1:2::1")
	th.Fail("2001:db8:1:2:ffff::9")
	if th.Wait("2001:db8:1:2::77") == 0 {
		t.Error("same /64 not shared")
	}
	if th.Wait("2001:db8:1:3::1") != 0 {
		t.Error("other /64 affected")
	}
}

func TestThrottleConcurrent(t *testing.T) {
	th := NewThrottle(5, time.Minute, nil)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				a := fmt.Sprintf("10.0.%d.%d", g, i%7)
				th.Fail(a)
				th.Wait(a)
				if i%50 == 0 {
					th.Reset(a)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestUserContext(t *testing.T) {
	if _, ok := UserID(context.Background()); ok {
		t.Error("empty context has a user")
	}
	if id, ok := UserID(WithUser(context.Background(), 7)); !ok || id != 7 {
		t.Errorf("got %d %v", id, ok)
	}
}

// TestThrottleAttemptAtomic: Attempt checks and records under one lock, so
// of many parallel attempts on one address exactly max may go ahead; a
// refused attempt records nothing.
func TestThrottleAttemptAtomic(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	th := NewThrottle(5, 15*time.Minute, func() time.Time { return now })
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if th.Attempt("192.0.2.1") == 0 {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if allowed != 5 {
		t.Fatalf("%d attempts went ahead, want 5", allowed)
	}
	if w := th.Attempt("192.0.2.1"); w != 15*time.Minute {
		t.Errorf("wait %v", w)
	}
	// refused attempts did not extend the wait
	now = now.Add(15*time.Minute + time.Second)
	if w := th.Attempt("192.0.2.1"); w != 0 {
		t.Errorf("after the window: %v", w)
	}
	th.Reset("192.0.2.1")
	if th.Wait("192.0.2.1") != 0 {
		t.Error("reset kept failures")
	}
}
