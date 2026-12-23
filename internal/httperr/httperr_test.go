package httperr

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/allister/allister/internal/netguard"
)

func TestCleanBody(t *testing.T) {
	long := strings.Repeat("é", 300)
	got := CleanBody([]byte("a\x00b\r\n\tc " + long))
	if strings.ContainsAny(got, "\x00\r\n\t") {
		t.Fatalf("control characters kept: %q", got)
	}
	if n := len([]rune(got)); n > MaxDetail {
		t.Fatalf("not cut: %d runes", n)
	}
	if !strings.HasPrefix(got, "ab c é") {
		t.Fatalf("got %q", got)
	}
}

func TestDetailShowsTextOfMarkupAndScrubsSecrets(t *testing.T) {
	rd := Redactor{Secrets: []string{"hunter22", "", "pw1"}, Markers: []string{"authorization"}}
	cases := map[string]string{
		`<?xml version="1.0"?><d:error xmlns:d="DAV:" xmlns:s="http://sabredav.org/ns"><s:exception>Sabre\DAV\Exception\NotFound</s:exception><s:message>File not found</s:message></d:error>`: `Sabre\DAV\Exception\NotFound File not found`,
		`<html><head><title>502 Bad Gateway</title><style>b{}</style></head><body><center><h1>502 Bad Gateway</h1></center><hr><center>nginx</center></body></html>`:                           "502 Bad Gateway 502 Bad Gateway nginx",
		"plain text with hunter22 inside": "plain text with [hidden] inside",
		// a secret too short to replace hides the whole message
		"wrong password pw1 for user": "",
		// a message that echoes the request is dropped
		"Authorization: Basic abc": "",
	}
	for in, want := range cases {
		if got := rd.Detail([]byte(in)); got != want {
			t.Errorf("Detail(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrubHidesMessagesWithShortSecrets(t *testing.T) {
	rd := Redactor{Secrets: []string{"abc", "longsecret"}}
	if got := rd.Scrub("dial tcp: lookup longsecret.example"); got != "dial tcp: lookup [hidden].example" {
		t.Fatalf("Scrub = %q", got)
	}
	if got := rd.Scrub("user abc refused"); got != "[hidden]" {
		t.Fatalf("Scrub with a short secret = %q", got)
	}
	if got := rd.Scrub("nothing to hide"); got != "nothing to hide" {
		t.Fatalf("Scrub = %q", got)
	}
}

func TestTransportErrorDropsTheURLAndKeepsTheCause(t *testing.T) {
	cause := errors.New("connection refused")
	rd := Redactor{Secrets: []string{"hunter22"}}
	err := rd.TransportError("WebDAV PUT x.zip", &url.Error{Op: "Put", URL: "https://u:hunter22@host/x.zip", Err: cause})
	if err.Error() != "WebDAV PUT x.zip: connection refused" || !errors.Is(err, cause) {
		t.Fatalf("got %v (wraps cause: %v)", err, errors.Is(err, cause))
	}
	err = rd.TransportError("op", fmt.Errorf("proxy said hunter22"))
	if err.Error() != "op: proxy said [hidden]" {
		t.Fatalf("got %v", err)
	}
}

// TestTransportErrorHidesARefusedAddress: a refused private address is named
// as such, but what the name resolved to is not shown.
func TestTransportErrorHidesARefusedAddress(t *testing.T) {
	cause := fmt.Errorf("%w: 192.168.178.20", netguard.ErrNotPublic)
	err := Redactor{}.TransportError("op", &url.Error{Op: "Get", URL: "https://nas.local/", Err: cause})
	if !errors.Is(err, netguard.ErrNotPublic) || strings.Contains(err.Error(), "192.168") {
		t.Fatalf("got %v", err)
	}
}
