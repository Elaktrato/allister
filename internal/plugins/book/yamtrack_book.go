package book

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/yamtrack"
)

// yamtrackBookImporter keeps the book rows of a Yamtrack general export as
// Book entries. Yamtrack stores an Open Library book by its edition id
// (OL…M; older exports may hold a work id, OL…W); such a row keeps the id as
// an "olid" external id, which the Open Library source looks up. Rows from
// another source (Hardcover) or manual rows become manual entries, the
// Hardcover ones with a note. Rows of other media types are only counted
// (Ignored); a duplicated (source, id) pair is reported once.
type yamtrackBookImporter struct{}

var _ plugin.Importer = yamtrackBookImporter{}

// olidPattern is an Open Library edition or work id.
var olidPattern = regexp.MustCompile(`^OL[1-9][0-9]{0,11}[MW]$`)

func (yamtrackBookImporter) Parse(ctx context.Context, r io.Reader) (plugin.ParseResult, error) {
	if err := ctx.Err(); err != nil {
		return plugin.ParseResult{}, err
	}
	rows, err := yamtrack.ParseRaw(r)
	if err != nil {
		return plugin.ParseResult{}, fmt.Errorf("%w: %w", plugin.ErrBadInput, err)
	}
	var res plugin.ParseResult
	seen := map[string]bool{}
	for _, row := range rows {
		if !strings.EqualFold(row.MediaType, KindBook) {
			res.Ignored++
			continue
		}
		title := plugin.SingleLine(row.Title, maxTitleRunes)
		key := ""
		if id := strings.TrimSpace(row.MediaID); id != "" {
			key = strings.ToLower(row.Source) + "|" + id
		}
		if key != "" && seen[key] {
			res.Skipped = append(res.Skipped, plugin.SkippedRow{Line: row.Line, Title: title, Reason: "duplicate book row"})
			continue
		}
		if row.Status == "" {
			// Skipped before claiming the id, so a later valid duplicate is kept.
			res.Skipped = append(res.Skipped, plugin.SkippedRow{Line: row.Line, Title: title,
				Reason: "unknown status " + plugin.SingleLine(row.StatusRaw, maxNoteRunes)})
			continue
		}
		entry, reason := yamtrackBookEntry(row, title)
		if reason != "" {
			res.Skipped = append(res.Skipped, plugin.SkippedRow{Line: row.Line, Title: title, Reason: reason})
			continue
		}
		if key != "" {
			seen[key] = true
		}
		res.Entries = append(res.Entries, entry)
	}
	return res, nil
}

// yamtrackBookEntry maps one book row to the contract entry. The second return
// is a skip reason; the entry is valid when it is empty.
func yamtrackBookEntry(row yamtrack.RawRow, title string) (plugin.ParsedEntry, string) {
	source := strings.ToLower(strings.TrimSpace(row.Source))
	id := strings.TrimSpace(row.MediaID)
	olid := ""
	if source == SourceOpenLibrary && olidPattern.MatchString(strings.ToUpper(id)) {
		olid = strings.ToUpper(id)
	}
	if title == "" {
		if olid == "" {
			return plugin.ParsedEntry{}, "book row has no title"
		}
		title = "Open Library " + olid
	}
	e := plugin.ParsedEntry{
		Kind: KindBook, Title: title, Status: row.Status, Rating: row.Rating,
		StartedOn: row.StartedOn, FinishedOn: row.FinishedOn,
		Comment:  plugin.MultiLine(row.Comment, maxCommentRunes),
		CoverURL: plugin.HTTPSURL(row.ImageURL),
	}
	if row.Progress > 0 {
		e.Progress = map[string]float64{"pages": float64(row.Progress)}
	}
	switch {
	case olid != "":
		e.ExternalIDs = map[string]string{"olid": olid}
	case source == SourceOpenLibrary && id != "":
		e.Notes = append(e.Notes, fmt.Sprintf("Open Library id %q is not valid; saved as a manual entry", plugin.SingleLine(id, 40)))
	case source != "manual" && source != "" && id != "":
		e.Notes = append(e.Notes, fmt.Sprintf("source %q is not Open Library; saved as a manual entry", plugin.SingleLine(row.Source, 40)))
	}
	// The parser already cut the comment to the cap and does not say so, so a
	// comment of exactly that length is reported as truncated.
	if utf8.RuneCountInString(row.Comment) >= maxCommentRunes {
		e.Notes = append(e.Notes, fmt.Sprintf("comment truncated to %d characters", maxCommentRunes))
	}
	for _, n := range row.Notes {
		if n = plugin.SingleLine(n, maxNoteRunes); n != "" {
			e.Notes = append(e.Notes, n)
		}
	}
	return e, ""
}
