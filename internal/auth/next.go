package auth

import (
	"strings"
	"unicode"
)

// SafeNext returns raw when it is a same-site path worth redirecting to after
// login, otherwise "/". It must start with a single "/", contain no backslash
// or control character, and not be the login page itself.
func SafeNext(raw string) string {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	for _, r := range raw {
		if r == '\\' || unicode.IsControl(r) {
			return "/"
		}
	}
	path, _, _ := strings.Cut(raw, "?")
	if path == "/login" {
		return "/"
	}
	return raw
}
