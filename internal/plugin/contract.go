// Package plugin defines the data-only plugin contract of Allister and the
// registry that loads plugins.
//
// A plugin is described by a Manifest (plain, versioned data) plus request/
// response behaviour (Source, Importer, Exporter) whose inputs and outputs are
// plain data too. No Go type, database handle or HTTP handler crosses the
// contract, so a runtime loader can later sit behind the same shapes. Every
// type in this package round-trips through encoding/json unchanged.
package plugin

// ContractVersion is the contract major version this core speaks. A manifest
// declaring a different major is refused.
const ContractVersion = 1

// ProgressType is one member of the CLOSED core enum of progress types.
// Plugins cannot invent one; adding a type is a core change plus a contract
// version bump. Percent is a whole number 0 to 100, Duration whole seconds,
// Count and Pages whole numbers.
type ProgressType string

const (
	Count    ProgressType = "count"
	Pages    ProgressType = "pages"
	Percent  ProgressType = "percent"
	Duration ProgressType = "duration"
)

// ProgressTypes returns the closed enum in a stable order.
func ProgressTypes() []ProgressType { return []ProgressType{Count, Pages, Percent, Duration} }

// ValidProgressType reports whether t is a member of the closed enum.
func ValidProgressType(t ProgressType) bool {
	for _, v := range ProgressTypes() {
		if v == t {
			return true
		}
	}
	return false
}

// FieldType is the type of an item field.
type FieldType string

const (
	FieldText   FieldType = "text"
	FieldNumber FieldType = "number"
	FieldDate   FieldType = "date"
	FieldEnum   FieldType = "enum"
	FieldList   FieldType = "list"
	FieldURL    FieldType = "url"
)

// FieldTypes returns every field type in a stable order.
func FieldTypes() []FieldType {
	return []FieldType{FieldText, FieldNumber, FieldDate, FieldEnum, FieldList, FieldURL}
}

func validFieldType(t FieldType) bool {
	for _, v := range FieldTypes() {
		if v == t {
			return true
		}
	}
	return false
}

// StatusClass is one of the five fixed core status classes; plugins only
// supply labels for them.
type StatusClass string

const (
	Planned   StatusClass = "planned"
	Active    StatusClass = "active"
	Paused    StatusClass = "paused"
	Completed StatusClass = "completed"
	Dropped   StatusClass = "dropped"
)

// StatusClasses returns the five classes in a stable order.
func StatusClasses() []StatusClass {
	return []StatusClass{Planned, Active, Paused, Completed, Dropped}
}

// FieldDef declares one typed item field. Unit is an optional short unit
// label of a number field ("eps", "pages"): a single line of at most 20
// characters without control characters, shown after the number wherever
// the core prints the value ("37 eps"); empty means none and is omitted
// from JSON.
type FieldDef struct {
	Key        string    `json:"key"`
	Label      string    `json:"label"`
	Type       FieldType `json:"type"`
	EnumValues []string  `json:"enum_values,omitempty"`
	Min        *float64  `json:"min,omitempty"`
	Max        *float64  `json:"max,omitempty"`
	Show       bool      `json:"show,omitempty"`
	Editable   bool      `json:"editable,omitempty"`
	Filterable bool      `json:"filterable,omitempty"`
	Sortable   bool      `json:"sortable,omitempty"`
	Required   bool      `json:"required,omitempty"`
	Unit       string    `json:"unit,omitempty"`
	// SourceRefresh marks a value the source keeps current (a statistic
	// such as a community score): the bulk update from source replaces it
	// even when one is stored. Only a field that is not Editable may set
	// it, so it never overwrites an owner's edit.
	SourceRefresh bool `json:"source_refresh,omitempty"`
}

// StatusLabels names the five status classes for one media kind.
type StatusLabels struct {
	Planned   string `json:"planned"`
	Active    string `json:"active"`
	Paused    string `json:"paused"`
	Completed string `json:"completed"`
	Dropped   string `json:"dropped"`
}

// ProgressDef is one eligible progress track. The same Type may appear more
// than once with different keys and labels. TotalField, when set, names a
// number field of the kind that supplies the track's total. ShortLabel is an
// optional abbreviation of Label for tight places such as the cards.
type ProgressDef struct {
	Key            string       `json:"key"`
	Type           ProgressType `json:"type"`
	Label          string       `json:"label"`
	LabelPlural    string       `json:"label_plural,omitempty"`
	ShortLabel     string       `json:"short_label,omitempty"`
	TotalField     string       `json:"total_field,omitempty"`
	ResetOnPrimary bool         `json:"reset_on_primary,omitempty"`
}

// PluralLabel is the track's plural label (the timeline reads "Pages 5-7"):
// LabelPlural when the plugin declares one, else Label with an "s".
func (d ProgressDef) PluralLabel() string {
	if d.LabelPlural != "" {
		return d.LabelPlural
	}
	return d.Label + "s"
}

// ProgressSpec lists the eligible progress tracks of a kind, the default
// combination of active track keys, every allowed combination, and the
// primary key (a count or pages track) the "+1" action applies to. An empty
// PrimaryKey hides "+1".
type ProgressSpec struct {
	Eligible     []ProgressDef `json:"eligible,omitempty"`
	Defaults     []string      `json:"defaults,omitempty"`
	Combinations [][]string    `json:"combinations,omitempty"`
	PrimaryKey   string        `json:"primary_key,omitempty"`
	// GroupKey names an eligible count track that groups the primary track's
	// units (a release's season maps to it). Optional; empty for none.
	GroupKey string `json:"group_key,omitempty"`
	// Upgrades move existing items from one allowed combination to a larger
	// one (a plugin that now tracks more by default). The core applies each
	// upgrade once per installation, at startup; items switched back to From
	// afterwards keep it. Optional.
	Upgrades []ProgressUpgrade `json:"upgrades,omitempty"`
}

// ProgressUpgrade switches every item whose active progress keys equal From
// (as a set) to To. ID (a key, unique within the kind) records that the
// upgrade ran; never reuse or rename it. From and To are allowed
// combinations and To contains From plus at least one more key. Stored
// values are kept: an added key shows the value it held while inactive.
type ProgressUpgrade struct {
	ID   string   `json:"id"`
	From []string `json:"from"`
	To   []string `json:"to"`
}

// SectionType is one of the core's fixed page building blocks.
type SectionType string

const (
	SectionInfo            SectionType = "info"
	SectionText            SectionType = "text"
	SectionTitles          SectionType = "titles"
	SectionRelated         SectionType = "related"
	SectionPeople          SectionType = "people"
	SectionGenres          SectionType = "genres"
	SectionTags            SectionType = "tags"
	SectionRecommendations SectionType = "recommendations"
	SectionLinks           SectionType = "links"
	// SectionAchievements lists the item's achievements (see Achievement).
	SectionAchievements SectionType = "achievements"
	// SectionGroups lists how many units each group of the item has (see
	// GroupCount). It needs ProgressSpec.GroupKey.
	SectionGroups SectionType = "groups"
)

// SectionTypes returns every section type in a stable order.
func SectionTypes() []SectionType {
	return []SectionType{SectionInfo, SectionText, SectionTitles, SectionRelated, SectionPeople,
		SectionGenres, SectionTags, SectionRecommendations, SectionLinks, SectionAchievements, SectionGroups}
}

func validSectionType(t SectionType) bool {
	for _, v := range SectionTypes() {
		if v == t {
			return true
		}
	}
	return false
}

// SectionDef places one building block on the item overview. Field, when set,
// must name a field of the kind. Roles labels the credit roles of a people
// section.
type SectionDef struct {
	Type  SectionType `json:"type"`
	Label string      `json:"label,omitempty"`
	Field string      `json:"field,omitempty"`
	Roles []string    `json:"roles,omitempty"`
}

// TermDef enables genres or tags as first-class metadata of a kind.
type TermDef struct {
	Enabled    bool   `json:"enabled"`
	Label      string `json:"label,omitempty"`
	Editable   bool   `json:"editable,omitempty"`
	Filterable bool   `json:"filterable,omitempty"`
}

// Core columns of the list table: values the core keeps for every entry,
// which a kind may offer as columns by key (ColumnDef.Key). The title column
// is always shown and is not one of them.
const (
	ColumnProgress = "progress"
	ColumnRating   = "rating"
	ColumnStatus   = "status"
	ColumnUpdated  = "updated"
)

// ColumnAchievements is an optional core column ("23 / 50"): a kind whose
// importer brings achievements may offer it by key. It is not one of
// CoreColumns, because most kinds have none.
const ColumnAchievements = "achievements"

// CoreColumns returns the closed set of core column keys in a stable order
// (a fresh slice).
func CoreColumns() []string {
	return []string{ColumnProgress, ColumnRating, ColumnStatus, ColumnUpdated}
}

// ColumnDef offers one column of the kind's list table. Key names a field of
// the kind or a core column (CoreColumns, ColumnAchievements); Label overrides the heading (the
// field's label, or the core's "Progress", "Score", "Status", "Updated"):
// a single line of at most 40 characters. Default columns are shown until
// the user chooses, in declaration order. Hide is the screen width the
// column needs: "" always shown, "sm", "md" or "lg" from that width on.
type ColumnDef struct {
	Key     string `json:"key"`
	Label   string `json:"label,omitempty"`
	Default bool   `json:"default,omitempty"`
	Hide    string `json:"hide,omitempty"`
}

// StatsDef declares how a kind derives time and units for the Statistics page.
// It is optional; when set, at least one of Time and Units is set. Time says
// how a kind's time is measured, Units which progress track counts its units.
type StatsDef struct {
	Time  *StatsTimeDef  `json:"time,omitempty"`
	Units *StatsUnitsDef `json:"units,omitempty"`
}

// StatsTimeDef is the time measure of a kind. Label names it on the page.
// DurationKey is an eligible duration progress; CompletedField a number field
// holding the total of a completed item. UnitsKey (a count or pages progress)
// and PerUnitField (a number field giving the time per unit) go together.
// At least one source (DurationKey, CompletedField, or the UnitsKey and
// PerUnitField pair) is required.
type StatsTimeDef struct {
	Label          string `json:"label"`
	DurationKey    string `json:"duration_key,omitempty"`
	CompletedField string `json:"completed_field,omitempty"`
	UnitsKey       string `json:"units_key,omitempty"`
	PerUnitField   string `json:"per_unit_field,omitempty"`
}

// StatsUnitsDef names the units a kind counts: Key is a count or pages
// progress of the kind, LabelPlural its plural label ("Items").
type StatsUnitsDef struct {
	Key         string `json:"key"`
	LabelPlural string `json:"label_plural"`
}

// KindDef is one media kind of a plugin. TitleLanguages are the language
// tags of its titles; the user picks one of them per plugin. TitleFallback is
// the optional order of title languages the core tries when an item has no
// title in the chosen language (each a member of TitleLanguages, listed
// once); after it, or without it, the item's first stored title is shown.
// It is omitted from JSON when empty. Columns, when set, are the columns its
// list table offers (see ColumnDef); without them the core derives the table
// from the fields. It is omitted from JSON when empty. Stats, when set, is the
// kind's statistics declaration (see StatsDef).
type KindDef struct {
	Key            string       `json:"key"`
	Label          string       `json:"label"`
	LabelPlural    string       `json:"label_plural"`
	Fields         []FieldDef   `json:"fields,omitempty"`
	Genres         TermDef      `json:"genres"`
	Tags           TermDef      `json:"tags"`
	Statuses       StatusLabels `json:"statuses"`
	Progress       ProgressSpec `json:"progress"`
	Sections       []SectionDef `json:"sections,omitempty"`
	TitleLanguages []string     `json:"title_languages"`
	TitleFallback  []string     `json:"title_fallback,omitempty"`
	Columns        []ColumnDef  `json:"columns,omitempty"`
	Stats          *StatsDef    `json:"stats,omitempty"`
	// SeriesHint names the kind's own fields that already carry a series
	// title and a position in it, so the core can propose series groups.
	SeriesHint *SeriesHintDef `json:"series_hint,omitempty"`
	// SeriesFields are extra fields of this kind's series groups, validated
	// like Fields; their keys must not collide with the core's own series
	// keys (see ReservedSeriesKeys).
	SeriesFields []FieldDef `json:"series_fields,omitempty"`
	// SeriesLink names the kind whose entries a series of this kind can be
	// linked to, and which of its fields fill the series' own data.
	SeriesLink *SeriesLinkDef `json:"series_link,omitempty"`
	// Repeat names the kind's wording for starting an entry again. Optional;
	// the core falls back to neutral labels.
	Repeat *RepeatDef `json:"repeat,omitempty"`
	// Length lists the measures of how long an entry is (in minutes or in
	// units). Optional; a kind without it has no length filter.
	Length []LengthDef `json:"length,omitempty"`
	// AltTitles says the kind stores alternative titles (synonyms) under the
	// reserved language AltTitleLang; they are searchable but never shown as
	// the title.
	AltTitles bool `json:"alt_titles,omitempty"`
	// Banner says the kind's items can carry a banner image (ItemData.BannerURL).
	Banner bool `json:"banner,omitempty"`
	// Trailer says the kind's items can carry a trailer link (ItemData.Trailer).
	Trailer bool `json:"trailer,omitempty"`
	// AdultField names an enum field of the kind whose value "yes" marks an
	// adult item.
	AdultField string `json:"adult_field,omitempty"`
	// Ongoing says how to tell that more units of an item will be released.
	// Optional; without it the core treats every known total as final.
	Ongoing *OngoingDef `json:"ongoing,omitempty"`
}

// OngoingDef names an enum field of the kind and those of its values that
// mean more units can still be released. The core hides an active entry at
// its known total from Up next while the item is ongoing, and asks the
// source once a day for higher totals and the field's current value.
type OngoingDef struct {
	Field  string   `json:"field"`
	Values []string `json:"values"`
}

// AltTitleLang is the reserved title language of alternative titles. It must
// not appear in a kind's TitleLanguages or TitleFallback.
const AltTitleLang = "alt"

// LengthDef is one length measure of a kind. Exactly one shape is valid:
// Field (minutes), UnitsField with PerUnitField (units times minutes per
// unit), or UnitsField alone (a plain unit count).
type LengthDef struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Field        string `json:"field,omitempty"`          // number field in minutes
	UnitsField   string `json:"units_field,omitempty"`    // number field counting units
	PerUnitField string `json:"per_unit_field,omitempty"` // number field, minutes per unit
}

// InMinutes reports whether the measure yields minutes: a Field, or
// UnitsField together with PerUnitField.
func (d LengthDef) InMinutes() bool {
	return d.Field != "" || (d.UnitsField != "" && d.PerUnitField != "")
}

// RepeatDef holds a kind's labels for repeat runs: Action is the button that
// starts the next run, Marker the badge on an active repeat run.
type RepeatDef struct {
	Action string `json:"action"`
	Marker string `json:"marker"`
}

// RepeatAction is the label of the "start again" button.
func (k KindDef) RepeatAction() string {
	if k.Repeat != nil && k.Repeat.Action != "" {
		return k.Repeat.Action
	}
	return "Start again"
}

// RepeatMarker is the badge text of an active repeat run.
func (k KindDef) RepeatMarker() string {
	if k.Repeat != nil && k.Repeat.Marker != "" {
		return k.Repeat.Marker
	}
	return "Again"
}

// ReservedSeriesKeys are the keys of the series data the core owns; a kind's
// SeriesFields must not use them.
func ReservedSeriesKeys() []string {
	return []string{"cover", "description", "started_on", "ended_on", "finished", "parts_total"}
}

// SeriesLinkDef declares which kind of the same plugin a series can be linked
// to (Kind) and which of that kind's fields fill the series' description
// (DescriptionField, text), start and end date (StartField, EndField, date)
// and expected number of parts (PartsField, number). Each field is optional.
type SeriesLinkDef struct {
	Kind             string `json:"kind"`
	DescriptionField string `json:"description_field,omitempty"`
	StartField       string `json:"start_field,omitempty"`
	EndField         string `json:"end_field,omitempty"`
	PartsField       string `json:"parts_field,omitempty"`
}

// SeriesHintDef points at fields of the same kind: TitleField (an optional
// text field) holds the series title, PositionField (an optional number
// field) the entry's position in it, ReleaseField (an optional date field)
// the date used for derived series dates. A hint names at least one field.
type SeriesHintDef struct {
	TitleField    string `json:"title_field,omitempty"`
	PositionField string `json:"position_field,omitempty"`
	ReleaseField  string `json:"release_field,omitempty"`
}

// KeyField is one named credential field of a source ("client_id"). Name is a
// lower-case slug, unique within the source; Label is its single-line caption;
// Secret masks the stored value. Its meaning is set by KeyFields on SourceInfo.
type KeyField struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Secret bool   `json:"secret,omitempty"`
}

// SourceInfo describes a data source. URLPatterns look like
// "example.org/item/{id}"; the core matches pasted URLs against them so no
// plugin code parses URLs.
type SourceInfo struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	RequestsPerMinute int      `json:"requests_per_minute"`
	ExternalIDTypes   []string `json:"external_id_types,omitempty"`
	SupportsLookup    bool     `json:"supports_lookup,omitempty"`
	// SupportsSchedule: the source implements ScheduleSource (the core then
	// keeps its airing schedule for the calendar feed).
	SupportsSchedule bool     `json:"supports_schedule,omitempty"`
	LinkLabel        string   `json:"link_label,omitempty"`
	URLPatterns      []string `json:"url_patterns,omitempty"`
	// Kinds lists the kinds this source serves. Empty means every kind.
	Kinds []string `json:"kinds,omitempty"`
	// KeyLabel, when set, means the source needs a credential the user stores
	// in Settings; the core shows this label ("API key", "Access token").
	KeyLabel string `json:"key_label,omitempty"`
	// KeyHelp is one optional sentence telling the user where to get it.
	KeyHelp string `json:"key_help,omitempty"`
	// KeyFields, when set, means the source needs several named credentials
	// (1 to 4) under the group label KeyLabel instead of one key.
	KeyFields []KeyField `json:"key_fields,omitempty"`
	// KeyOptional marks the credential as optional: the source works without
	// it (with lower limits), so the core never reports "needs key". It
	// requires KeyLabel or KeyFields.
	KeyOptional bool `json:"key_optional,omitempty"`
}

// ImporterInfo describes an import format. ResolveVia names the declared
// source used to look up ExternalIDType (that source must have
// SupportsLookup and list ExternalIDType in its ExternalIDTypes, unless
// ResolveByTitle is set and the source does not list it: then it is only
// searched; an empty ResolveVia makes the importer manual-only); FallbackTitleLang is the title
// language of the manual entry kept when nothing matches. ExternalIDLabel is
// an optional human name of ExternalIDType ("Example DB"): a single line of
// at most 40 characters; the core shows such an id as "<label> #<value>"
// (the type itself when empty). UnmatchedNote is an optional sentence the
// core shows on an imported item that the source did not match (a manual
// item that still carries its ExternalIDType id), for example "Imported from
// Example CSV; Example DB had no match for #{id}.": a single line of at most
// 200 characters without control characters, in which every "{id}" is
// replaced by the item's id of ExternalIDType, every "{title}" by its title
// and every "{year}" by its year field (see FillUnmatchedNote). Empty means
// the core's own neutral sentence.
type ImporterInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	FileHint string   `json:"file_hint,omitempty"`
	Accept   []string `json:"accept,omitempty"`
	// AccountLabel names the account field of an AccountImporter ("Username");
	// empty means the importer takes a file.
	AccountLabel       string   `json:"account_label,omitempty"`
	ExternalIDType     string   `json:"external_id_type,omitempty"`
	ExternalIDLabel    string   `json:"external_id_label,omitempty"`
	ResolveVia         string   `json:"resolve_via,omitempty"`
	ResolveViaFallback []string `json:"resolve_via_fallback,omitempty"`
	// ResolveByTitle makes the import runner resolve rows without an id of
	// ExternalIDType by an exact title and year search on the ResolveVia
	// source only (the fallbacks are not searched). It requires ResolveVia; a source that does
	// not list ExternalIDType (or an importer without one) needs no
	// SupportsLookup, because it is only searched and the id is kept on the
	// entry. A listed ExternalIDType is still looked up and needs it.
	ResolveByTitle    bool   `json:"resolve_by_title,omitempty"`
	ManualRows        bool   `json:"manual_rows,omitempty"`
	FallbackTitleLang string `json:"fallback_title_lang,omitempty"`
	UnmatchedNote     string `json:"unmatched_note,omitempty"`
	// IdlePause says the importer's rows carry ParsedEntry.LastActive and
	// opts the plugin into the core's idle rule: the plugin's settings page
	// offers a cutoff in days, and a row whose status is Active but whose
	// last activity is older than the cutoff is imported as Paused (an
	// existing Completed or Dropped entry keeps its status). It requires
	// AccountLabel (an account importer, which is the one that repeats).
	IdlePause bool `json:"idle_pause,omitempty"`
	// AchievementSource names the declared source whose request pace the
	// importer's achievement calls keep. Setting it says the importer is an
	// AchievementImporter: the core asks it for the achievements of every
	// row with ParsedEntry.HasAchievements, and completes an entry whose
	// achievements are all unlocked. It requires AccountLabel.
	AchievementSource string `json:"achievement_source,omitempty"`
}

// ExporterInfo describes an export format.
type ExporterInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Extension string `json:"extension"`
	MIME      string `json:"mime"`
}

// Manifest is the complete declarative description of a plugin. Icon is the
// optional NAME of a Material Symbols icon ("live_tv", "menu_book"): plain
// data, lower-case letters, digits and "_", 1 to 40 characters. The core
// shows it next to the plugin's navigation entry; empty means the core's
// default icon. It is omitted from JSON when empty.
type Manifest struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Version         string         `json:"version"`
	ContractVersion int            `json:"contract_version"`
	DefaultEnabled  bool           `json:"default_enabled"`
	Icon            string         `json:"icon,omitempty"`
	Kinds           []KindDef      `json:"kinds"`
	Sources         []SourceInfo   `json:"sources,omitempty"`
	Importers       []ImporterInfo `json:"importers,omitempty"`
	Exporters       []ExporterInfo `json:"exporters,omitempty"`
}
