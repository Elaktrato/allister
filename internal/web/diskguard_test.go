package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestUploadRefusedWhenDiskNearlyFull: an upload that would leave less than
// minFreeBytes on the data disk is refused with 507 before it is read
// (threat model T7: one user's uploads must not fill the disk for
// everyone); small forms and a disk with room pass.
func TestUploadRefusedWhenDiskNearlyFull(t *testing.T) {
	old := freeSpace
	t.Cleanup(func() { freeSpace = old })
	var free uint64
	freeSpace = func(string) (uint64, bool) { return free, true }
	s := &server{deps: Deps{DataDir: t.TempDir()}}
	reached := false
	h := s.diskGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	post := func(size int) int {
		reached = false
		r := httptest.NewRequest(http.MethodPost, "/settings/backup/restore", bytes.NewReader(make([]byte, size)))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code == http.StatusOK && !reached {
			t.Fatal("200 without the handler")
		}
		return rec.Code
	}
	free = minFreeBytes + 1<<20
	if code := post(4 << 20); code != http.StatusInsufficientStorage {
		t.Errorf("big upload, little room: %d", code)
	}
	if reached {
		t.Error("the handler ran")
	}
	if code := post(1 << 10); code != http.StatusOK {
		t.Errorf("small form, little room: %d", code)
	}
	free = minFreeBytes + 100<<20
	if code := post(4 << 20); code != http.StatusOK {
		t.Errorf("big upload, room enough: %d", code)
	}
}
