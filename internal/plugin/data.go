package plugin

import "time"

// Dates in this contract (FieldValue.Date, ParsedEntry.StartedOn/FinishedOn,
// ExportEntry.StartedOn/FinishedOn) are CALENDAR DAYS: the value is the UTC
// midnight of that day and only the date part is meaningful. The type stays
// *time.Time (JSON RFC 3339, e.g. 2024-03-05T00:00:00Z). Nothing in this
// package enforces the convention: producers (plugins, importers) should
// supply UTC-midnight values, and consumers that persist dates (the library,
// added in a later task) should normalise them with DateOnly.

// DateOnly returns the UTC midnight of t's calendar date (in t's own zone).
func DateOnly(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Title is one title of an item in one language.
type Title struct {
	Lang string `json:"lang"`
	Text string `json:"text"`
}

// FieldValue is the typed value of one field; only the member matching the
// field type is set.
type FieldValue struct {
	Text string     `json:"text,omitempty"`
	Num  *float64   `json:"num,omitempty"`
	Date *time.Time `json:"date,omitempty"` // calendar day, UTC midnight by convention (see DateOnly)
	List []string   `json:"list,omitempty"`
}

// PersonRef identifies a person at a source.
type PersonRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ImageURL string `json:"image_url,omitempty"`
	URL      string `json:"url,omitempty"`
}

// Credit is a person with a role on an item. With is an optional counterpart
// ("character, voiced by X": Person is the character, With the voice actor).
// Detail is an optional free-text qualifier of the role shown next to it (for
// example MAIN or SUPPORTING for a character): a single line of at most
// 100 characters (the library rejects control characters and longer values);
// empty means none and is omitted from JSON.
type Credit struct {
	Role     string     `json:"role"`
	Detail   string     `json:"detail,omitempty"`
	Person   PersonRef  `json:"person"`
	With     *PersonRef `json:"with,omitempty"`
	WithRole string     `json:"with_role,omitempty"`
}

// ItemSummary is the short form of an item as returned by search. URL is an
// optional http(s) link to the item's page on the source site (used for
// relations the core cannot link internally, for example an item of a kind
// no installed plugin has); empty means none and is omitted from JSON. The core only ever
// renders it as a link when it is https.
type ItemSummary struct {
	Source   string                `json:"source"`
	ID       string                `json:"id"`
	Kind     string                `json:"kind"`
	Titles   []Title               `json:"titles,omitempty"`
	Fields   map[string]FieldValue `json:"fields,omitempty"`
	CoverURL string                `json:"cover_url,omitempty"`
	URL      string                `json:"url,omitempty"`
}

// Relation links an item to a related item.
type Relation struct {
	Kind string      `json:"kind"`
	Item ItemSummary `json:"item"`
}

// Tag is a named tag with an optional relevance rank (0 to 100) and spoiler flag.
type Tag struct {
	Name    string `json:"name"`
	Rank    *int   `json:"rank,omitempty"`
	Spoiler bool   `json:"spoiler,omitempty"`
}

// ItemData is the full form of an item as returned by Details/Lookup.
type ItemData struct {
	ItemSummary
	ExternalURL string            `json:"external_url,omitempty"`
	ExternalIDs map[string]string `json:"external_ids,omitempty"`
	Relations   []Relation        `json:"relations,omitempty"`
	Genres      []string          `json:"genres,omitempty"`
	Tags        []Tag             `json:"tags,omitempty"`
	// BannerURL is the HTTPS URL of a banner image, when the kind declares one.
	BannerURL string `json:"banner_url,omitempty"`
	// Trailer is the item's trailer, when the kind declares one.
	Trailer *Trailer `json:"trailer,omitempty"`
	// Links are further external links of the item (label and HTTPS URL).
	Links []Link `json:"links,omitempty"`
	// Groups are the unit counts of the item's groups, when the kind has a
	// group track (ProgressSpec.GroupKey). Empty means that the source does
	// not know them.
	Groups []GroupCount `json:"groups,omitempty"`
}

// GroupCount is how many units of the primary track one group of an item
// has: group Number of the group track has Units units. Both are 1 or more.
type GroupCount struct {
	Number int `json:"number"`
	Units  int `json:"units"`
}

// Trailer is a link to an item's trailer with an optional thumbnail.
type Trailer struct {
	URL          string `json:"url"`
	ThumbnailURL string `json:"thumbnail_url,omitempty"`
}

// Link is a labelled external link of an item.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// ParsedEntry is one normalised row produced by an importer.
type ParsedEntry struct {
	Kind        string                `json:"kind"`
	Title       string                `json:"title"`
	ExternalIDs map[string]string     `json:"external_ids,omitempty"`
	Status      StatusClass           `json:"status,omitempty"`
	Rating      *int                  `json:"rating,omitempty"`
	Progress    map[string]float64    `json:"progress,omitempty"`
	StartedOn   *time.Time            `json:"started_on,omitempty"`  // calendar day, UTC midnight by convention (see DateOnly)
	FinishedOn  *time.Time            `json:"finished_on,omitempty"` // calendar day, UTC midnight by convention (see DateOnly)
	Comment     string                `json:"comment,omitempty"`
	CoverURL    string                `json:"cover_url,omitempty"`
	Fields      map[string]FieldValue `json:"fields,omitempty"`
	// UpdatedAt is the entry's source-side modification time when the source
	// knows one (an account import does; a file export usually does not).
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// LastActive is the source's time of the user's last activity on the
	// row's item (an instant, not a calendar day); nil when the source does
	// not know it. The import runner reads it for an importer with
	// ImporterInfo.IdlePause.
	LastActive *time.Time `json:"last_active,omitempty"`
	// HasAchievements asks the import runner to fetch the item's
	// achievements (ImporterInfo.AchievementSource).
	HasAchievements bool     `json:"has_achievements,omitempty"`
	Notes           []string `json:"notes,omitempty"`
}

// Achievement is one achievement of an item and whether the user has it.
// Key is the source's stable id within the item. UnlockedAt is an instant,
// nil when it is locked or the source does not know when it was unlocked.
type Achievement struct {
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Unlocked    bool       `json:"unlocked,omitempty"`
	UnlockedAt  *time.Time `json:"unlocked_at,omitempty"`
}

// SkippedRow reports an input row an importer could not use.
type SkippedRow struct {
	Line   int    `json:"line"`
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason"`
}

// ParseResult is the output of an importer. Skipped lists the rows the user
// should hear about; Ignored only counts rows that are not meant for this
// importer at all (another media type in a mixed export) and are not worth
// listing. Ignored is optional (omitted when 0), so it does not change the
// contract version.
type ParseResult struct {
	Entries []ParsedEntry `json:"entries,omitempty"`
	Skipped []SkippedRow  `json:"skipped,omitempty"`
	Ignored int           `json:"ignored,omitempty"`
}

// ExportEntry is one list entry handed to an exporter. Status, Rating,
// Progress and the dates are those of the entry's display run (the run the
// list shows); Runs holds every run, oldest first. Notes are the entry's
// notes, UserTags its own tags and Lists the names of the custom lists it is
// in (both ordered by name, ignoring case).
type ExportEntry struct {
	Kind        string             `json:"kind"`
	Titles      []Title            `json:"titles,omitempty"`
	ExternalIDs map[string]string  `json:"external_ids,omitempty"`
	Status      StatusClass        `json:"status,omitempty"`
	Rating      *int               `json:"rating,omitempty"`
	Progress    map[string]float64 `json:"progress,omitempty"`
	StartedOn   *time.Time         `json:"started_on,omitempty"`  // calendar day, UTC midnight by convention (see DateOnly)
	FinishedOn  *time.Time         `json:"finished_on,omitempty"` // calendar day, UTC midnight by convention (see DateOnly)
	Notes       string             `json:"notes,omitempty"`
	Runs        []ExportRun        `json:"runs,omitempty"`
	UserTags    []string           `json:"user_tags,omitempty"`
	Lists       []string           `json:"lists,omitempty"`
	// Series is the title of the series group the entry belongs to and
	// SeriesPosition its position in it (0: none).
	Series         string `json:"series,omitempty"`
	SeriesPosition int    `json:"series_position,omitempty"`
}

// ExportRun is one run (viewing, reading, playthrough) of an exported entry:
// its number (1 for the first), state, review and every stored progress
// value.
type ExportRun struct {
	Number     int                `json:"number"`
	Status     StatusClass        `json:"status,omitempty"`
	Rating     *int               `json:"rating,omitempty"`
	Review     string             `json:"review,omitempty"`
	Progress   map[string]float64 `json:"progress,omitempty"`
	StartedOn  *time.Time         `json:"started_on,omitempty"`  // calendar day, UTC midnight by convention (see DateOnly)
	FinishedOn *time.Time         `json:"finished_on,omitempty"` // calendar day, UTC midnight by convention (see DateOnly)
}
