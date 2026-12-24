package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
)

// KindSeriesCover is the job kind handled by SeriesCover.
const KindSeriesCover = "series_cover"

// SeriesCoverPayload is the payload of a series_cover job.
type SeriesCoverPayload struct {
	// UserID is the series' user (see SyncPayload.UserID).
	UserID   int64 `json:"user_id"`
	SeriesID int64 `json:"series_id"`
	// PluginID names the series' plugin: the queue pauses the job while the
	// plugin is disabled (WithPluginGate).
	PluginID string `json:"plugin_id"`
}

// SeriesCoverJob is the web.Deps.SeriesCoverJob of the production wiring:
// the kind and payload of the cover job of user userID's series.
func SeriesCoverJob(userID int64, pluginID string, seriesID int64) (kind string, payload any) {
	return KindSeriesCover, SeriesCoverPayload{UserID: userID, SeriesID: seriesID, PluginID: pluginID}
}

// SeriesCover returns the handler of series_cover jobs: it downloads a cover
// the series still holds as a remote URL (from a restored backup) and stores
// the file, unless the cover changed meanwhile. A series that is gone or has
// no remote cover is a success. A failed download keeps the URL and is not
// retried (ErrPermanent): each attempt can hold the queue until the client's
// timeout, and the next save of the series asks again.
func SeriesCover(deps SyncDeps) Handler {
	return endIfUserGone(deps.Library, seriesCover(deps))
}

// seriesCover is SeriesCover without the end for a deleted user.
func seriesCover(deps SyncDeps) Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p SeriesCoverPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("series cover: bad payload: %w: %w", err, ErrPermanent)
		}
		if err := checkUser(fmt.Sprintf("series cover %d", p.SeriesID), p.UserID); err != nil {
			return err
		}
		lib := deps.Library.For(p.UserID)
		ser, err := lib.SeriesByID(ctx, p.SeriesID)
		if errors.Is(err, library.ErrNoSeries) {
			return nil // deleted meanwhile
		}
		if err != nil {
			return fmt.Errorf("series cover %d: %w", p.SeriesID, err)
		}
		if !covers.IsRemote(ser.CoverPath) {
			return nil
		}
		name, err := covers.Download(ctx, deps.HTTP, deps.CoversDir, ser.CoverPath)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("series cover %d: %w: %w", ser.ID, err, ErrPermanent)
		}
		ok, err := lib.SetSeriesCoverIf(ctx, ser.ID, ser.CoverPath, name)
		if err != nil {
			return fmt.Errorf("series cover %d: %w", ser.ID, err)
		}
		if !ok {
			discardDownload(ctx, deps, name)
		}
		return nil
	}
}
