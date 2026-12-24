package web

import (
	"log"
	"net/http"
)

// minFreeBytes is the space an upload must leave free on the data disk.
const minFreeBytes = 512 << 20

// minGuardedBody is the body size from which the disk guard looks: smaller
// forms are not worth a filesystem call.
const minGuardedBody = 1 << 20

// diskGuard refuses (507) a POST whose body is larger than minGuardedBody
// (or of unknown length) when storing it would leave less than minFreeBytes
// free on the disk of DataDir: a restore, an import, a cover or a font
// upload by one user must not fill the disk that every user's database,
// covers and backups live on (threat model T7). Without a DataDir, or where
// the free space cannot be read, nothing is refused.
func (s *server) diskGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || s.deps.DataDir == "" || (r.ContentLength >= 0 && r.ContentLength < minGuardedBody) {
			h.ServeHTTP(w, r)
			return
		}
		free, ok := freeSpace(s.deps.DataDir)
		need := uint64(minFreeBytes)
		if r.ContentLength > 0 {
			need += uint64(r.ContentLength)
		}
		if ok && free < need {
			log.Printf("upload refused: %d MiB free on the data disk", free>>20)
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Allister's disk is almost full, so this upload was refused. Free some space and try again.", http.StatusInsufficientStorage)
			return
		}
		h.ServeHTTP(w, r)
	})
}
