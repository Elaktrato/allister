package autobackup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/allister/allister/internal/netguard"
)

// TestPublicOnlyClient: a target on PublicOnlyClient cannot reach a server
// on loopback (threat model T9), and the error names no address.
func TestPublicOnlyClient(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	for name, tg := range map[string]Target{
		"webdav": NewWebDAV(srv.URL+"/f/", "u", "p", PublicOnlyClient()),
		"s3":     NewS3(srv.URL, "us-east-1", "b", "", "ak", "sk", true, PublicOnlyClient()),
	} {
		err := TestTarget(context.Background(), tg)
		if !errors.Is(err, netguard.ErrNotPublic) {
			t.Errorf("%s: err = %v, want ErrNotPublic", name, err)
			continue
		}
		if strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%s: the error names the address: %v", name, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests reached the loopback server", hits.Load())
	}
}
