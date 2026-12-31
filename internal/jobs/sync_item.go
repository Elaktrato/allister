package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// KindSyncItem is the job kind handled by SyncItem.
const KindSyncItem = "sync_item"

// manualSource is the source of items typed in by the user: there is
// nothing to fetch for them.
const manualSource = "manual"

// SyncPayload is the payload of a sync_item job.
type SyncPayload struct {
	// UserID is the item's user: the job works on that user's library and
	// the queue's gate reads that user's plugin switch. A payload without
	// one fails at once (ErrPermanent).
	UserID int64 `json:"user_id"`
	ItemID int64 `json:"item_id"`
	// PluginID names the item's plugin. It must match the stored item, and
	// the queue pauses the job while the plugin is disabled (WithPluginGate).
	PluginID string `json:"plugin_id"`
	// CoverOnly limits the job to downloading the item's remote cover,
	// banner and trailer thumbnail: it never asks the source, never touches
	// the credits, the schedule or the sync state (taking a source's cover
	// on "Update from source").
	CoverOnly bool `json:"cover_only,omitempty"`
}

// SyncJobFor returns the web.Deps.SyncJobs entry of a plugin: the kind and
// payload of the sync job of user userID's newly saved item itemID.
func SyncJobFor(pluginID string) func(userID, itemID int64) (kind string, payload any) {
	return func(userID, itemID int64) (string, any) {
		return KindSyncItem, SyncPayload{UserID: userID, ItemID: itemID, PluginID: pluginID}
	}
}

// CoverJobFor returns the kind and payload of a cover-only sync job of user
// userID's item itemID of the plugin (see SyncPayload.CoverOnly).
func CoverJobFor(pluginID string) func(userID, itemID int64) (kind string, payload any) {
	return func(userID, itemID int64) (string, any) {
		return KindSyncItem, SyncPayload{UserID: userID, ItemID: itemID, PluginID: pluginID, CoverOnly: true}
	}
}

// SyncDeps are the dependencies of the SyncItem handler.
type SyncDeps struct {
	// Library is the instance root: each job works on the view of its
	// payload's user (Library.For).
	Library  *library.Store
	Registry *plugin.Registry
	// HTTP downloads the images; nil gets covers.Download's default client.
	HTTP *http.Client
	// CoversDir is DATA_DIR/covers.
	CoversDir string
}

// SyncItem returns the handler of sync_item jobs. It downloads a remote
// cover, a remote banner and a remote trailer thumbnail (each stored only
// while the item still holds the URL the job started from; the banner and
// the thumbnail are optional decoration: a failed download of either keeps
// its URL and is only logged, it never makes the sync partial or asks for a
// retry; so does any image that will not come, see settled), fetches the credits from the item's plugin source (Source.People),
// stores them and downloads the people's images. It ends with sync_state
// done, or partial plus a wrapped ErrRetryLater when only images failed, or
// partial plus the source's error when the credits could not be fetched
// (wrapped with ErrRetryLater for rate limits and unavailability,
// ErrPermanent for a bad answer, a plain error otherwise); a source that
// still needs its credential (ErrNotConfigured) keeps the stored credits and
// finishes done. A deleted item is a success; a payload whose plugin id does
// not match the item fails at once (ErrPermanent). A manual item, or an item
// whose plugin does not provide its source, has nothing to fetch: only its
// remote images are downloaded. The job works on the library of the
// payload's user, so another user's item reads as deleted; a payload
// without a user fails at once.
func SyncItem(deps SyncDeps) Handler {
	return endIfUserGone(deps.Library, syncItem(deps))
}

// syncItem is SyncItem without the end for a deleted user.
func syncItem(deps SyncDeps) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p SyncPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("sync item: bad payload: %w: %w", err, ErrPermanent)
		}
		if err := checkUser(fmt.Sprintf("sync item %d", p.ItemID), p.UserID); err != nil {
			return err
		}
		lib := deps.Library.For(p.UserID)
		it, err := lib.Item(ctx, p.ItemID)
		if err != nil {
			return fmt.Errorf("sync item %d: %w", p.ItemID, err)
		}
		if it == nil {
			return nil // deleted meanwhile
		}
		if it.PluginID != p.PluginID {
			return fmt.Errorf("sync item %d: job names plugin %q but the item belongs to plugin %q: %w",
				it.ID, p.PluginID, it.PluginID, ErrPermanent)
		}
		if p.CoverOnly {
			return downloadCoverOnly(ctx, deps, lib, it)
		}
		src, err := itemSource(deps.Registry, it)
		if err != nil {
			return err
		}
		if src == nil {
			return syncCoverOnly(ctx, deps, lib, it)
		}

		failures, err := downloadItemImages(ctx, deps, lib, it)
		if err != nil {
			return fmt.Errorf("sync item %d: %w", it.ID, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		credits, known, err := fetchCredits(ctx, lib, it, src)
		if err != nil {
			return err
		}
		if known {
			failed, err := storeCredits(ctx, deps, lib, it.ID, credits)
			if err != nil {
				return err
			}
			failures = append(failures, failed...)
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		// the calendar feed's schedule: best effort, the feed reports stale
		// ones and the sync_schedule job retries them
		if err := refreshSchedule(ctx, lib, deps.Registry, it, false); err != nil {
			log.Printf("sync item %d: schedule: %v", it.ID, err)
		}
		return finishSync(ctx, lib, it.ID, failures)
	}
}

// itemSource returns the plugin source the item came from, or nil when there
// is none to ask: a manual item, or a plugin that does not provide the source.
func itemSource(reg *plugin.Registry, it *library.Item) (plugin.Source, error) {
	pl, ok := reg.Get(it.PluginID)
	if !ok {
		return nil, fmt.Errorf("sync item %d: plugin %q is not installed", it.ID, it.PluginID)
	}
	if it.Source == manualSource {
		return nil, nil
	}
	return pl.Source(it.Source), nil
}

// fetchCredits asks the item's source for its credits. known is false when
// the source cannot answer until its credential is configured: the stored
// credits then stay. An error is the job's result, and the item is marked
// partial (except when the context ended).
func fetchCredits(ctx context.Context, lib *library.Library, it *library.Item, src plugin.Source) (credits []plugin.Credit, known bool, err error) {
	credits, err = src.People(ctx, it.Kind, it.SourceID)
	switch {
	case err == nil:
		return credits, true, nil
	case errors.Is(err, plugin.ErrNotFound):
		return nil, true, nil
	case errors.Is(err, plugin.ErrNotConfigured):
		// The source has no usable credential: it cannot answer until the
		// user configures it, so retrying is pointless. Keep the stored
		// credits and images and finish; the key itself is never logged.
		return nil, false, nil
	case ctx.Err() != nil:
		return nil, false, ctx.Err()
	}
	if serr := setState(ctx, lib, it.ID, "partial"); serr != nil {
		log.Printf("sync item %d: %v", it.ID, serr)
	}
	switch {
	case errors.Is(err, plugin.ErrRateLimited), errors.Is(err, plugin.ErrUnavailable):
		// Short source trouble: retry on the bounded partial path
		// instead of burning attempts (the cause stays in the chain).
		return nil, false, fmt.Errorf("sync item %d: people: %w: %w", it.ID, err, ErrRetryLater)
	case errors.Is(err, plugin.ErrBadResponse):
		// The source answered with unusable data: it will answer the
		// same way again, so fail at once instead of retrying.
		return nil, false, fmt.Errorf("sync item %d: people: %w: %w", it.ID, err, ErrPermanent)
	}
	return nil, false, fmt.Errorf("sync item %d: people: %w", it.ID, err)
}

// storeCredits saves the item's credits and downloads the images of its
// people that are still remote. A failed download is returned as a
// description (an image that will not come is only logged, see settled)
// and the others are still tried.
func storeCredits(ctx context.Context, deps SyncDeps, lib *library.Library, itemID int64, credits []plugin.Credit) (failures []string, err error) {
	if err := lib.SaveCredits(ctx, itemID, credits); err != nil {
		return nil, fmt.Errorf("sync item %d: %w", itemID, err)
	}
	people, err := lib.ItemPeople(ctx, itemID)
	if err != nil {
		return nil, fmt.Errorf("sync item %d: %w", itemID, err)
	}
	for _, person := range people {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !covers.IsRemote(person.ImagePath) {
			continue
		}
		name, err := covers.Download(ctx, deps.HTTP, deps.CoversDir, person.ImagePath)
		if settled(ctx, itemID, fmt.Sprintf("person %d", person.ID), err) {
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("person %d: %v", person.ID, err))
			continue
		}
		ok, err := lib.SetPersonImagePathIf(ctx, person.ID, person.ImagePath, name)
		if err != nil {
			return nil, fmt.Errorf("sync item %d: %w", itemID, err)
		}
		if !ok {
			discardDownload(ctx, deps, name)
		}
	}
	return failures, nil
}

// finishSync marks the item done, or partial with a later retry when images
// failed.
func finishSync(ctx context.Context, lib *library.Library, itemID int64, failures []string) error {
	if len(failures) == 0 {
		return setState(ctx, lib, itemID, "done")
	}
	if err := setState(ctx, lib, itemID, "partial"); err != nil {
		return err
	}
	return fmt.Errorf("sync item %d: %d image(s) failed (first: %s): %w", itemID, len(failures), failures[0], ErrRetryLater)
}

// syncCoverOnly finishes an item without a source to ask (a manual item or a
// plugin without the item's source): there are no credits to fetch, but the
// remote image URLs (an imported entry's cover, a banner, a trailer
// thumbnail) are downloaded. A failed cover download leaves the URL in
// place, marks the item partial and asks for a later retry (a failed
// banner or thumbnail is only logged, see downloadItemImages).
func syncCoverOnly(ctx context.Context, deps SyncDeps, lib *library.Library, it *library.Item) error {
	failures, err := downloadItemImages(ctx, deps, lib, it)
	if err != nil {
		return fmt.Errorf("sync item %d: %w", it.ID, err)
	}
	if len(failures) > 0 {
		if serr := setState(ctx, lib, it.ID, "partial"); serr != nil {
			return serr
		}
		return fmt.Errorf("sync item %d: %s: %w", it.ID, failures[0], ErrRetryLater)
	}
	return setState(ctx, lib, it.ID, "done")
}

// downloadCoverOnly downloads the item's remote cover, banner and trailer
// thumbnail and stores them; the sync state is left as it is. A failed
// cover download keeps the URL and asks for a later retry (a failed banner
// or thumbnail is only logged).
func downloadCoverOnly(ctx context.Context, deps SyncDeps, lib *library.Library, it *library.Item) error {
	failures, err := downloadItemImages(ctx, deps, lib, it)
	if err != nil {
		return fmt.Errorf("sync item %d: %w", it.ID, err)
	}
	if len(failures) > 0 {
		return fmt.Errorf("sync item %d: %s: %w", it.ID, failures[0], ErrRetryLater)
	}
	return nil
}

// downloadItemImages downloads the item's remote cover, banner and trailer
// thumbnail (each only while it is still a URL) and stores the files
// (compare-and-set). A failed cover download is returned as a description
// and the URL stays; the others are still tried. The banner and the
// thumbnail are optional decoration: a failed download of either keeps its
// URL and is logged, never returned, so it does not hold the item partial. The
// same goes for any image that will not come (settled).
// A cancelled context or a storage error is the returned error.
func downloadItemImages(ctx context.Context, deps SyncDeps, lib *library.Library, it *library.Item) ([]string, error) {
	type image struct {
		what     string
		url      string
		set      func(ctx context.Context, id int64, from, to string) (bool, error)
		optional bool
	}
	images := []image{
		{"cover", it.CoverPath, lib.SetCoverPathIf, false},
		{"banner", it.BannerPath, lib.SetBannerPath, true},
	}
	if it.Trailer != nil {
		images = append(images, image{"trailer thumbnail", it.Trailer.ThumbnailURL, lib.SetTrailerThumb, true})
	}
	var failures []string
	for _, img := range images {
		if !covers.IsRemote(img.url) {
			continue
		}
		name, err := covers.Download(ctx, deps.HTTP, deps.CoversDir, img.url)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if settled(ctx, it.ID, img.what, err) {
				continue
			}
			if img.optional {
				log.Printf("sync item %d: %s: %v (the URL stays)", it.ID, img.what, err)
				continue
			}
			failures = append(failures, fmt.Sprintf("%s: %v", img.what, err))
			continue
		}
		ok, err := img.set(ctx, it.ID, img.url, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			discardDownload(ctx, deps, name)
		}
	}
	return failures, nil
}

// settled reports whether a failed image download is not worth another try,
// and logs it: the image is over covers.MaxImageBytes (the same URL answers
// with the same size every time), or the server still says there is no such
// image on the job's last run. The URL then stays (pages show the remote
// image) and the sync can finish instead of being queued again at every start.
func settled(ctx context.Context, itemID int64, what string, err error) bool {
	if !errors.Is(err, covers.ErrTooLarge) && (!errors.Is(err, covers.ErrGone) || !lastRun(ctx)) {
		return false
	}
	log.Printf("sync item %d: %s: %v (the URL stays, no retry)", itemID, what, err)
	return true
}

func setState(ctx context.Context, lib *library.Library, id int64, state string) error {
	if err := lib.SetSyncState(ctx, id, state); err != nil {
		return fmt.Errorf("sync item %d: set state %s: %w", id, state, err)
	}
	return nil
}

// discardDownload removes a downloaded file that lost its compare-and-set,
// unless another row (of any user: the files are shared) references the
// same content-hash name. Failures only
// leave a harmless orphan and are logged.
func discardDownload(ctx context.Context, deps SyncDeps, name string) {
	used, err := deps.Library.ImageReferenced(ctx, name)
	if err != nil {
		log.Printf("sync: discard %s: %v", name, err)
		return
	}
	if used {
		return
	}
	if err := os.Remove(filepath.Join(deps.CoversDir, name)); err != nil && !os.IsNotExist(err) {
		log.Printf("sync: discard %s: %v", name, err)
	}
}
