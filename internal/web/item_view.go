package web

// View building of the generic item overview: the view structs fed to
// item.html and sections.html, the building-block sections and the value
// formatting (all text is escaped by html/template).

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/numfmt"
	"github.com/allister/allister/internal/plugin"
)

type personView struct {
	Name, Image, ExtURL, LocalURL string
}

func livePersonView(p plugin.PersonRef) personView {
	return personView{Name: p.Name, Image: httpURL(p.ImageURL), ExtURL: httpsURL(p.URL)}
}

func savedPersonView(p library.Person) personView {
	return personView{Name: p.Name, Image: covers.Src(p.ImagePath), ExtURL: httpsURL(p.ExternalURL),
		LocalURL: "/people/" + strconv.FormatInt(p.ID, 10)}
}

// creditView is one credit: the person, the role qualifier (Detail) and the
// optional counterpart with its role label (WithRole, e.g. "Voice actor").
type creditView struct {
	Role     string
	Person   personView
	Detail   string
	With     *personView
	WithRole string
}

type titleRow struct{ Label, Text string }

type linkCard struct {
	Title, Type, Href, Cover string
	External                 bool
}

type infoRow struct{ Label, Text, Href string }

type relatedRow struct {
	Kind, Title, Type, Href string
	External                bool
}

type chipView struct{ Name, Rank string }

type extLink struct{ Label, Href string }

// sectionView is one rendered building block; only the members of its Type
// are set. Sections without data are never built.
type sectionView struct {
	Type          plugin.SectionType
	Heading       string
	Info          []infoRow
	Paragraphs    []string
	Titles        []titleRow
	Related       []relatedRow
	Credits       []creditView
	CreditsFailed bool
	Chips         []chipView
	Spoilers      []chipView
	Links         []extLink
	// LoadURL is the recommendations endpoint the placeholder loads.
	LoadURL string
	// Achievements is the achievements section's data.
	Achievements *achievementsView
	// Groups are the groups section's rows; MoreGroups the ones folded away.
	Groups, MoreGroups []groupRow
}

// groupRow is one group and its unit count ("Volume 2", "12 chapters").
type groupRow struct{ Name, Units string }

// groupsShown is how many groups the section shows before it folds the rest.
const groupsShown = 12

// groupRows labels the groups with the kind's group and primary tracks.
func groupRows(k plugin.KindDef, groups []plugin.GroupCount) []groupRow {
	group, _ := k.Progress.Track(k.Progress.GroupKey)
	unit, _ := k.Progress.Track(k.Progress.PrimaryKey)
	rows := make([]groupRow, len(groups))
	for i, g := range groups {
		label := unit.PluralLabel()
		if g.Units == 1 {
			label = unit.Label
		}
		rows[i] = groupRow{Name: group.Label + " " + strconv.Itoa(g.Number), Units: fmtNum(float64(g.Units)) + " " + lowerFirst(label)}
	}
	return rows
}

type progressView struct{ Label, Value string }

// entryView is the list summary of an item in the list.
type entryView struct {
	Status, Rating, Comment, EditURL string
	// EditHXURL loads the edit dialog into the overview and returns to it.
	EditHXURL string
	Progress  []progressView
	// StartURL and StartLabel: the "start again" form (a completed
	// display run only); Return is its return path, the overview.
	StartURL, StartLabel, Return string
	// StillAiring: a completed entry with upcoming releases, shown with a
	// note instead of the start again form.
	StillAiring bool
	// the repeat marker and count of the list (see repeatBadges)
	RepeatMarker string
	Repeats      int
	RepeatsTitle string
	// UserTags are the entry's own tags, each linking to the list filtered by it.
	UserTags []tagLink
}

// tagLink is an own tag linking to its filtered list.
type tagLink struct{ Name, Href string }

// partLink is a link to a neighbouring part of a series.
type partLink struct{ Title, Href string }

// seriesNavView is the "Part N of <series>" block of a part's overview.
type seriesNavView struct {
	Title, Href, RemoveURL string
	Position               int
	SpinOff                bool
	Prev, Next             *partLink
}

// makeSeriesView is the "Make this a series" form (Title is the prefill).
type makeSeriesView struct{ Action, Title string }

// trailerView is the trailer tile: the video page (Href, opened in a new
// tab) and the local thumbnail (Thumb, "" until it is downloaded).
type trailerView struct{ Href, Thumb string }

type itemView struct {
	Title, Cover string
	// Banner is the local banner image of a kind that declares one ("" for
	// none, and while it is not downloaded); Trailer the trailer tile of a
	// kind that declares one.
	Banner  string
	Trailer *trailerView
	// Series is set for a part of a series, MakeSeries for a listed entry in
	// none, AddToSeriesURL (with SeriesTitle) when the overview was reached
	// from a search into a series and the entry can join it.
	Series         *seriesNavView
	MakeSeries     *makeSeriesView
	AddToSeriesURL string
	SeriesTitle    string
	// AddToListURL (with ListName) when the overview was reached from a
	// search into a custom list; ListPicker is the "Lists" form of a listed
	// entry.
	AddToListURL string
	ListName     string
	ListPicker   *listPickerView
	PartialSync  bool
	Entry        *entryView
	// AddURL opens the add dialog (items not in the list).
	AddURL string
	// MatchURL, MatchLabel and UnmatchedHint: a manual item that can be
	// matched to the plugin's source.
	MatchURL, MatchLabel, UnmatchedHint string
	// DetailsURL opens "Edit details" (every saved item); it returns to
	// the overview. MergeURL is the "Merge with…" search of a saved item.
	DetailsURL, MergeURL string
	// UpdateURL, UpdateLabel: the "Update from source" link of a saved item
	// whose source is declared, implemented and not manual.
	UpdateURL, UpdateLabel string
	// UpdateNotice reports a finished refresh (?updated=N).
	UpdateNotice string
	Sections     []sectionView
	Dialog       *entryForm
	Match        *matchView
	// Runs is the run history of a listed item, newest first; RunDialog an
	// open run form, NoteDialog an open unit note form (no JavaScript).
	Runs       []runView
	RunDialog  *runDialog
	NoteDialog *noteDialog
}

// itemView builds the overview of li. A failing credential read (the "Match
// to" label names the configured default source) is returned.
func (s *server) itemView(ctx context.Context, li *loadedItem) (itemView, error) {
	m, k, d := li.man, li.kind, li.data
	lang := s.titleLang(ctx, m)
	v := itemView{Title: library.ResolveTitle(d.Titles, lang, k.TitleFallback)}
	if v.Title == "" {
		v.Title = "(untitled)"
	}
	if it := li.saved; it != nil {
		overview := itemURL(m, d.Source, d.ID, d.Kind)
		v.Cover = covers.Src(it.CoverPath)
		v.PartialSync = it.SyncState != "done"
		v.DetailsURL = itemAction(m, d.Source, d.ID, d.Kind, "edit", url.Values{"return": {overview}})
		v.MergeURL = "/" + url.PathEscape(m.ID) + "/merge/pick?" + url.Values{"keep": {strconv.FormatInt(it.ID, 10)}}.Encode()
		if it.Source != manualSource && hasSource(m, it.Source) && s.source(m.ID, it.Source) != nil {
			v.UpdateURL, v.UpdateLabel = itemAction(m, d.Source, d.ID, d.Kind, "refresh", nil), "Update from source"
		}
		if it.Source == manualSource && len(m.Sources) > 0 {
			def, err := s.defaultSourceForKind(ctx, m, d.Kind)
			if err != nil {
				return itemView{}, err
			}
			v.MatchURL, v.MatchLabel = itemAction(m, d.Source, d.ID, d.Kind, "match", nil), "Match to "+def.Name
			v.UnmatchedHint = unmatchedHint(m, it)
		}
		if li.entry != nil {
			v.Entry = entrySummary(k, it, li.entry)
			v.Entry.EditHXURL = v.Entry.EditURL + "?" + url.Values{"return": {overview}}.Encode()
			tags, err := s.libFor(ctx).EntryTags(ctx, []int64{it.ID})
			if err != nil {
				return itemView{}, err
			}
			for _, name := range tags[it.ID] {
				v.Entry.UserTags = append(v.Entry.UserTags, tagLink{Name: name,
					Href: filteredListURL(m, it.Kind, "all", "", 1, listFilters{UserTags: []string{name}})})
			}
			if li.entry.Status == library.Completed {
				if v.Entry.StillAiring, err = s.libFor(ctx).StillAiring(ctx, it.ID); err != nil {
					return itemView{}, err
				}
			}
			if li.entry.Status == library.Completed && !v.Entry.StillAiring {
				v.Entry.StartURL = "/list/" + strconv.FormatInt(it.ID, 10) + "/runs"
				v.Entry.StartLabel, v.Entry.Return = k.RepeatAction(), overview
			}
			if v.Runs, err = s.runHistory(ctx, k, it, li.entry, overview); err != nil {
				return itemView{}, err
			}
			if err := s.seriesBlock(ctx, &v, li, lang); err != nil {
				return itemView{}, err
			}
		}
	} else {
		v.Cover = httpURL(d.CoverURL)
	}
	v.Banner, v.Trailer = extrasView(k, d)
	if v.Entry == nil {
		v.AddURL = addPath(m, d.Source, d.ID, d.Kind)
	}
	for _, sec := range k.Sections {
		if sv, ok := s.section(ctx, li, sec, lang); ok {
			v.Sections = append(v.Sections, sv)
		}
	}
	return v, nil
}

// extrasView is the banner and trailer of the item, each only when the kind
// declares it. Images come from the local store only: a URL not yet
// downloaded (and every image of a live item) shows no banner and a trailer
// tile without thumbnail, so the page never loads a third-party resource;
// the trailer link needs https.
func extrasView(k plugin.KindDef, d plugin.ItemData) (string, *trailerView) {
	local := func(ref string) string {
		if covers.IsRemote(ref) {
			return ""
		}
		return covers.Src(ref)
	}
	var banner string
	if k.Banner {
		banner = local(d.BannerURL)
	}
	var tr *trailerView
	if k.Trailer && d.Trailer != nil {
		if href := httpsURL(d.Trailer.URL); href != "" {
			tr = &trailerView{Href: href, Thumb: local(d.Trailer.ThumbnailURL)}
		}
	}
	return banner, tr
}

// itemLinks are the source link (when ok) followed by the item's own
// labelled links (https only).
func itemLinks(m plugin.Manifest, d plugin.ItemData) []extLink {
	var out []extLink
	if l, ok := sourceLink(m, d); ok {
		out = append(out, l)
	}
	for _, l := range d.Links {
		if href := httpsURL(l.URL); href != "" {
			out = append(out, extLink{Label: l.Label, Href: href})
		}
	}
	return out
}

// seriesBlock fills the series parts of the overview of a listed saved item:
// the part navigation, or the "Make this a series" form.
func (s *server) seriesBlock(ctx context.Context, v *itemView, li *loadedItem, lang string) error {
	m, k, it := li.man, li.kind, li.saved
	ser, pos, spinOff, err := s.libFor(ctx).SeriesOfItem(ctx, it.ID)
	if err != nil {
		return err
	}
	if ser == nil {
		title := v.Title
		if h := k.SeriesHint; h != nil && h.TitleField != "" {
			if t := strings.TrimSpace(it.Fields[h.TitleField].Text); t != "" {
				title = t
			}
		}
		v.MakeSeries = &makeSeriesView{Action: itemAction(m, it.Source, it.SourceID, it.Kind, "series", nil), Title: title}
		return nil
	}
	rows, err := s.libFor(ctx).SeriesParts(ctx, ser.ID, lang)
	if err != nil {
		return err
	}
	base := seriesURL(m.ID, ser.UID)
	order, err := s.libFor(ctx).SeriesPartsOrder(ctx, ser.ID)
	if err != nil {
		return err
	}
	block := map[int64]bool{}
	for _, p := range order {
		block[p.ItemID] = p.SpinOff
	}
	// previous and next stay inside the part's own block
	rows = slices.DeleteFunc(rows, func(row library.Row) bool { return block[row.Item.ID] != spinOff })
	nav := &seriesNavView{Title: ser.Title, Href: base, Position: pos, SpinOff: spinOff,
		RemoveURL: base + "/parts/" + strconv.FormatInt(it.ID, 10) + "/remove"}
	link := func(row library.Row) *partLink {
		t := row.Title
		if t == "" {
			t = "(untitled)"
		}
		return &partLink{Title: t, Href: itemURL(m, row.Item.Source, row.Item.SourceID, row.Item.Kind)}
	}
	for i, row := range rows {
		if row.Item.ID != it.ID {
			continue
		}
		if i > 0 {
			nav.Prev = link(rows[i-1])
		}
		if i < len(rows)-1 {
			nav.Next = link(rows[i+1])
		}
	}
	v.Series = nav
	return nil
}

func statusLabel(k plugin.KindDef, st library.Status) string {
	l := k.Statuses
	switch st {
	case library.Planned:
		return l.Planned
	case library.Active:
		return l.Active
	case library.Paused:
		return l.Paused
	case library.Completed:
		return l.Completed
	case library.Dropped:
		return l.Dropped
	}
	return string(st)
}

func entrySummary(k plugin.KindDef, it *library.Item, e *library.Entry) *entryView {
	v := &entryView{Status: statusLabel(k, e.Status), Rating: "–", Comment: e.Notes,
		EditURL: "/list/" + strconv.FormatInt(it.ID, 10) + "/edit"}
	if e.Rating != nil {
		v.Rating = strconv.Itoa(*e.Rating)
	}
	v.RepeatMarker, v.Repeats, v.RepeatsTitle = repeatBadges(k, *e)
	for _, key := range it.ProgressKeys {
		for _, def := range k.Progress.Eligible {
			if def.Key == key {
				v.Progress = append(v.Progress, progressView{Label: def.Label, Value: fmtProgress(def, e.Progress[key], it.Fields)})
			}
		}
	}
	return v
}

func fmtNum(f float64) string { return numfmt.Number(f) }

// maxShownSeconds caps a displayed duration at 999:59:59.
const maxShownSeconds = 999*3600 + 59*60 + 59

// fmtDuration formats whole seconds as h:mm:ss, clamped to 0..999:59:59.
func fmtDuration(v float64) string {
	sec := int64(maxShownSeconds)
	if v < maxShownSeconds {
		sec = int64(max(v, 0))
	}
	return fmt.Sprintf("%d:%02d:%02d", sec/3600, sec/60%60, sec%60)
}

// fmtProgress formats one progress value: count and pages "N / total" ("?"
// when the total field is declared but unknown, just "N" without one),
// percent "N%", duration h:mm:ss. A negative stored value shows as 0 and a
// duration is capped at 999:59:59, so a bad value never prints garbage.
func fmtProgress(def plugin.ProgressDef, v float64, fields map[string]plugin.FieldValue) string {
	if !(v > 0) { // also NaN
		v = 0
	}
	switch def.Type {
	case plugin.Percent:
		return fmtNum(v) + "%"
	case plugin.Duration:
		return fmtDuration(v)
	default:
		// counts and pages are plain numbers
	}
	out := fmtNum(v)
	if def.TotalField != "" {
		if t := fields[def.TotalField].Num; t != nil {
			out += " / " + fmtNum(*t)
		} else {
			out += " / ?"
		}
	}
	return out
}

// sourceName is the display name of a declared source, "the source" when the
// plugin does not declare it.
func sourceName(m plugin.Manifest, id string) string {
	if si, ok := sourceInfo(m, id); ok && si.Name != "" {
		return si.Name
	}
	return "the source"
}

// updateNotice is the message of a finished "Update from source": the number
// of parts written, or that nothing was.
func updateNotice(n int, source string) string {
	switch n {
	case 0:
		return "Nothing was updated."
	case 1:
		return "Updated 1 value from " + source + "."
	}
	return "Updated " + strconv.Itoa(n) + " values from " + source + "."
}

// sourceLink is the "View on ..." link of the item's external page (https
// only), ok false when there is none.
func sourceLink(m plugin.Manifest, d plugin.ItemData) (extLink, bool) {
	href := httpsURL(d.ExternalURL)
	if href == "" {
		return extLink{}, false
	}
	label := "External page"
	if si, ok := sourceInfo(m, d.Source); ok {
		label = si.LinkLabel
		if label == "" {
			label = "View on " + si.Name
		}
	}
	return extLink{Label: label, Href: href}, true
}

// fieldText formats a field value by its type (a number with its unit,
// "37 eps", minutes as "2h 16m"); href is set for an https url.
func fieldText(fd plugin.FieldDef, v plugin.FieldValue) (text, href string) {
	switch fd.Type {
	case plugin.FieldNumber:
		if v.Num != nil {
			text = numfmt.WithUnit(*v.Num, fd.Unit)
		}
	case plugin.FieldDate:
		if v.Date != nil {
			text = v.Date.Format("2006-01-02")
		}
	case plugin.FieldList:
		text = strings.Join(v.List, ", ")
	case plugin.FieldURL:
		text, href = v.Text, httpsURL(v.Text)
	default:
		text = v.Text
	}
	return text, href
}

// relationLabel is a relation kind key as a label: "side_story" -> "Side story".
func relationLabel(kind string) string {
	s := strings.ToLower(strings.ReplaceAll(kind, "_", " "))
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

func orID(title, id string) string {
	if title != "" {
		return title
	}
	if id != "" {
		return id
	}
	return "(untitled)"
}

// section builds one building block; ok is false when it has no data.
// Related items the plugin hides (summaryHider) are left out.
func (s *server) section(ctx context.Context, li *loadedItem, sec plugin.SectionDef, lang string) (sectionView, bool) {
	m, k, d := li.man, li.kind, li.data
	sv := sectionView{Type: sec.Type, Heading: sec.Label}
	heading := func(def string) {
		if sv.Heading == "" {
			sv.Heading = def
		}
	}
	switch sec.Type {
	case plugin.SectionInfo:
		heading("Information")
		for _, fd := range k.Fields {
			if !fd.Show {
				continue
			}
			if text, href := fieldText(fd, d.Fields[fd.Key]); text != "" {
				sv.Info = append(sv.Info, infoRow{Label: fd.Label, Text: text, Href: href})
			}
		}
		// the links, unless a links section shows them
		if !hasSection(k, plugin.SectionLinks) {
			sv.Links = itemLinks(m, d)
		}
		return sv, len(sv.Info) > 0 || len(sv.Links) > 0
	case plugin.SectionText:
		fd, ok := k.Field(sec.Field)
		if !ok {
			return sv, false
		}
		heading(fd.Label)
		for _, line := range strings.Split(d.Fields[fd.Key].Text, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				sv.Paragraphs = append(sv.Paragraphs, line)
			}
		}
		return sv, len(sv.Paragraphs) > 0
	case plugin.SectionTitles:
		heading("Titles")
		// the displayed title (ResolveTitle's choice) first, the rest in order
		first := library.ResolveTitleIndex(d.Titles, lang, k.TitleFallback)
		if first >= 0 {
			t := d.Titles[first]
			sv.Titles = append(sv.Titles, titleRow{Label: langLabel(t.Lang), Text: t.Text})
		}
		for i, t := range d.Titles {
			if i != first {
				sv.Titles = append(sv.Titles, titleRow{Label: langLabel(t.Lang), Text: t.Text})
			}
		}
		return sv, len(sv.Titles) > 0
	case plugin.SectionRelated:
		heading("Related")
		hidden, err := s.relatedHider(ctx, m, k, d.Relations)
		if err != nil {
			log.Printf("item %s/%s: related: %v", logSafe(m.ID), logSafe(d.ID), err)
		}
		for _, r := range d.Relations {
			if hidden(r.Item) {
				continue
			}
			row := relatedRow{Kind: relationLabel(r.Kind), Title: orID(library.ResolveTitle(r.Item.Titles, lang, titleFallback(m, k, r.Item.Kind)), r.Item.ID),
				Type: r.Item.Fields["type"].Text}
			switch {
			case r.Item.ID != "" && hasKind(m, r.Item.Kind) && hasSource(m, r.Item.Source):
				row.Href = itemURL(m, r.Item.Source, r.Item.ID, r.Item.Kind)
			case httpsURL(r.Item.URL) != "":
				row.Href, row.External = r.Item.URL, true
			}
			sv.Related = append(sv.Related, row)
		}
		return sv, len(sv.Related) > 0
	case plugin.SectionPeople:
		heading("People")
		for _, c := range li.credits {
			if len(sec.Roles) == 0 || slices.Contains(sec.Roles, c.Role) {
				sv.Credits = append(sv.Credits, c)
			}
		}
		sv.CreditsFailed = li.creditsFailed
		return sv, len(sv.Credits) > 0 || sv.CreditsFailed
	case plugin.SectionGenres:
		heading(orDefault(k.Genres.Label, "Genres"))
		for _, g := range d.Genres {
			sv.Chips = append(sv.Chips, chipView{Name: g})
		}
		return sv, len(sv.Chips) > 0
	case plugin.SectionTags:
		heading(orDefault(k.Tags.Label, "Tags"))
		for _, t := range d.Tags {
			c := chipView{Name: t.Name}
			if t.Rank != nil {
				c.Rank = strconv.Itoa(*t.Rank) + "%"
			}
			if t.Spoiler {
				sv.Spoilers = append(sv.Spoilers, c)
			} else {
				sv.Chips = append(sv.Chips, c)
			}
		}
		return sv, len(sv.Chips) > 0 || len(sv.Spoilers) > 0
	case plugin.SectionRecommendations:
		// only a placeholder: the recommendations load late, and only when
		// the item's source can supply them (never for a manual item)
		heading("Recommendations")
		if d.Source == manualSource || !hasSource(m, d.Source) || s.source(m.ID, d.Source) == nil {
			return sv, false
		}
		sv.LoadURL = recommendationsURL(m, d.Source, d.ID, d.Kind)
		return sv, true
	case plugin.SectionAchievements:
		heading("Achievements")
		if li.saved == nil {
			return sv, false
		}
		list, err := s.libFor(ctx).Achievements(ctx, li.saved.ID)
		if err != nil {
			log.Printf("item %s/%s: achievements: %v", logSafe(m.ID), logSafe(d.ID), err)
			return sv, false
		}
		sv.Achievements = buildAchievements(list, s.location(ctx))
		return sv, sv.Achievements != nil
	case plugin.SectionGroups:
		heading(library.GroupsLabel(k))
		sv.Groups = groupRows(k, d.Groups)
		if len(sv.Groups) > groupsShown+1 {
			sv.Groups, sv.MoreGroups = sv.Groups[:groupsShown], sv.Groups[groupsShown:]
		}
		return sv, len(sv.Groups) > 0
	case plugin.SectionLinks:
		sv.Links = itemLinks(m, d)
		return sv, len(sv.Links) > 0
	}
	return sv, false
}

func orDefault(s, def string) string {
	if s != "" {
		return s
	}
	return def
}
