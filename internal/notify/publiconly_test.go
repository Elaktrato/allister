package notify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allister/allister/internal/netguard"
	"github.com/allister/allister/internal/settings"
)

// TestPublicOnlyUsers: a user the PublicOnly option names cannot reach a
// target on loopback (threat model T9: no requests into the host's network
// for other users), and the error names no address; everyone else still
// can.
func TestPublicOnlyUsers(t *testing.T) {
	ctx := context.Background()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
	}))
	defer srv.Close()
	st := &fakeStore{cfg: settings.NotifyConfig{Target: settings.NotifyTargetWebhook, WebhookURL: srv.URL + "/hook"}}
	c := FromSettings(userOne(st), srv.Client(), PublicOnly(func(userID int64) bool { return userID != 1 }))

	tg, err := c.Target(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	err = tg.Send(ctx, Event{Type: Test, Title: "t"}, time.Now())
	if !errors.Is(err, netguard.ErrNotPublic) {
		t.Fatalf("user 2: err = %v, want ErrNotPublic", err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("the error names the address: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("user 2's request reached the loopback server")
	}

	tg, err = c.Target(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := tg.Send(ctx, Event{Type: Test, Title: "t"}, time.Now()); err != nil {
		t.Fatalf("user 1: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("user 1: %d requests", hits.Load())
	}
}
