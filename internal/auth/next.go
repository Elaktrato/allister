package auth

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SafeNext returns raw when it is a same-site path worth redirecting to after
// login, otherwise "/". It must start with a single "/", contain no backslash
// or control character, and not be the login page itself.
func SafeNext(raw string) string {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	if l := strings.ToLower(raw); strings.HasPrefix(l, "/%2f") || strings.HasPrefix(l, "/%5c") {
		return "/"
	}
	if !utf8.ValidString(raw) {
		return "/"
	}
	for _, r := range raw {
		if r == '\\' || unicode.IsControl(r) {
			return "/"
		}
	}
	path := raw
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if path == "/login" || path == "/login/" {
		return "/"
	}
	return raw
}
