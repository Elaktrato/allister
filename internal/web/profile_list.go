package web

// The read-only list pages of a profile: GET /u/{username}/{plugin} and
// GET /p/{token}/{plugin}. One kind of one of the owner's enabled plugins,
// the status tabs, the pager (100 rows a page, no scrolling) and a plain GET
// filter form over the visible fields only: the title search, the progress
// state, the score and the sort by title, score, progress or recent
// activity. Every other parameter is ignored, named in the notice and left
// out of every link the page makes. Rows come from profileRow, so no
// control is rendered; the page has no htmx.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// profileListView is the data of a profile's list page. The embedded
// listView feeds the shared list partials; its edit-related fields stay
// zero.
type profileListView struct {
	listView
	Username, Base string
	Own, Public    bool
	// Accounts and Link: the owner's switches, for the preview banner
	Accounts, Link bool
	// OverviewURL is the profile's overview; Action the filter form's
	// target (the list's path, without a query).
	OverviewURL, Action string
	// Kind is the kind key the form keeps (plugins with several kinds only),
	// Status the status tab and LinkView the view ("" for cards).
	Kind, Status, LinkView string
	// the filter form's state
	Q, Progress, RatingMin, RatingMax string
	Unrated, Zero                     bool
	Sorts, Dirs, ProgressStates       []option
	ClearURL                          string
}

// profileParamKeys are the parameters a profile list reads; every other
// key is ignored and named.
var profileParamKeys = []string{"kind", "status", "view", "page", "q", "progress", "rmin", "rmax", "unrated", "zero", "sort", "dir"}

// profileSorts are the sorts a profile list offers ("" is recent activity).
var profileSorts = []string{"", string(library.SortTitle), string(library.SortRating), string(library.SortProgress), string(library.SortUpdated)}

// parseProfileQuery reads a profile list request: parseListQuery, the view
// cards unless the URL says table, then only the visible filters kept.
// Every other parameter with a value (plugin fields, genres, tags, own
// tags, lists, the unmatched and partial flags, the length filter, the
// Series tab, a field sort) is dropped and named in Rejected.
func parseProfileQuery(m plugin.Manifest, q url.Values) listQuery {
	lq := parseListQuery(m, q)
	if lq.View == "" {
		lq.View = "cards"
	}
	f := lq.Filters
	kept := listFilters{Q: f.Q, Progress: f.Progress, RatingMin: f.RatingMin, RatingMax: f.RatingMax, Unrated: f.Unrated, Zero: f.Zero}
	rejected := slices.Clone(lq.Rejected)
	if slices.Contains(profileSorts, f.Sort) {
		kept.Sort, kept.Dir = f.Sort, f.Dir
	} else {
		rejected = append(rejected, "sort")
		if strings.TrimSpace(strings.Join(q["dir"], "")) != "" {
			rejected = append(rejected, "dir")
		}
	}
	for key, vals := range q {
		if slices.Contains(profileParamKeys, key) || strings.TrimSpace(strings.Join(vals, "")) == "" {
			continue
		}
		rejected = append(rejected, key)
	}
	slices.Sort(rejected)
	lq.Rejected = slices.Compact(rejected)
	lq.Filters, lq.Length, lq.Tab, lq.More = kept, lengthFilter{}, "", false
	return lq
}

// linkView is the view as a profile link carries it: cards, the default,
// is left out.
func linkView(view string) string {
	if view == "cards" {
		return ""
	}
	return view
}

// profileListURL is a profile list URL: the list URL of m under the
// profile's base. f must already be the profile's filters.
func profileListURL(sub *profileSubject, m plugin.Manifest, kind, status, view string, page int, f listFilters) string {
	return sub.base + filteredListURL(m, kind, status, linkView(view), page, f)
}

// manifest is the owner's enabled plugin of the path (ok false for
// any other id, a plugin the owner switched off included).
func (sub *profileSubject) manifest(id string) (plugin.Manifest, bool) {
	for _, m := range sub.plugins {
		if m.ID == id && len(m.Kinds) > 0 {
			return m, true
		}
	}
	return plugin.Manifest{}, false
}

// buildProfileList reads one list page of sub: the kind, status tab,
// filters and page of lq over the owner's visible rows of m.
func (s *server) buildProfileList(ctx context.Context, sub *profileSubject, m plugin.Manifest, lq listQuery) (profileListView, error) {
	k, _ := kindDef(m, lq.Kind)
	f := lq.Filters
	q := sub.query(ctx, s, m, k)
	q.Page, q.PageSize = lq.Page, listPageSize
	f.apply(k, &q)
	if lq.Status != "" && lq.Status != "all" {
		st := library.Status(lq.Status)
		q.Status = &st
	}
	counts, err := sub.lib.Counts(ctx, q)
	if errors.Is(err, library.ErrInvalid) && f.active() {
		// parseFilters checked every part, so this is a safety net: the
		// list without filters, saying so
		log.Printf("profile list: filters refused: %s", logSafe(err))
		lq.Filters, lq.Rejected = listFilters{}, append(lq.Rejected, "filters")
		return s.buildProfileList(ctx, sub, m, lq)
	}
	if err != nil {
		return profileListView{}, err
	}
	all := 0
	for _, n := range counts {
		all += n
	}
	anyEntries := all > 0
	if !anyEntries && f.narrows() {
		plain, err := sub.lib.Counts(ctx, sub.query(ctx, s, m, k))
		if err != nil {
			return profileListView{}, err
		}
		for _, n := range plain {
			anyEntries = anyEntries || n > 0
		}
	}
	pg, err := sub.lib.List(ctx, q, sub.titleLang(ctx, s, m))
	if err != nil {
		return profileListView{}, err
	}
	at := func(status, view string, page int, g listFilters) string {
		return profileListURL(sub, m, k.Key, status, view, page, g)
	}
	v := profileListView{
		listView: listView{Heading: k.LabelPlural, Title: sub.owner.Username + " · " + k.LabelPlural, AnyEntries: anyEntries,
			Total: pg.Total, Filtered: f.narrows(), View: lq.View, EmptyNoun: lowerFirst(k.LabelPlural)},
		Username: sub.owner.Username, Base: sub.base, Own: sub.own, Public: sub.public,
		Accounts: sub.owner.Accounts, Link: sub.owner.Link != "",
		OverviewURL: sub.base, Action: sub.base + "/" + url.PathEscape(m.ID), Status: lq.Status, LinkView: linkView(lq.View),
		Q: f.Q, Progress: string(f.Progress), Unrated: f.Unrated, Zero: f.Zero,
		ClearURL: at(lq.Status, lq.View, 1, listFilters{}),
	}
	if len(m.Kinds) > 1 {
		v.Kind = k.Key
	}
	if f.RatingMin != nil {
		v.RatingMin = strconv.Itoa(*f.RatingMin)
	}
	if f.RatingMax != nil {
		v.RatingMax = strconv.Itoa(*f.RatingMax)
	}
	v.Notice, v.NoticeMore = noticeKeys(lq.Rejected)
	v.Sorts, v.Dirs = profileSortOptions(f)
	v.ProgressStates = append(v.ProgressStates, option{Value: "", Label: "Any", Selected: f.Progress == ""})
	for _, ps := range progressStates {
		v.ProgressStates = append(v.ProgressStates, option{Value: string(ps), Label: progressStateLabels[ps], Selected: f.Progress == ps})
	}
	head := func(key, label string) headView {
		h := sortHead(m, k.Key, lq.Status, linkView(lq.View), f, lengthFilter{}, key, label)
		h.Href = sub.base + h.Href
		return h
	}
	v.Head.Title = head(string(library.SortTitle), "Title")
	for _, c := range profileColumns() {
		var h headView
		switch c.Core {
		case plugin.ColumnProgress:
			h = head(string(library.SortProgress), c.Label)
		case plugin.ColumnRating:
			h = head(string(library.SortRating), c.Label)
		default:
			h = headView{Label: c.Label}
		}
		h.Hide = phoneHide(c)
		v.Head.Columns = append(v.Head.Columns, h)
	}
	for _, row := range pg.Rows {
		v.Rows = append(v.Rows, profileRow(m, row, sub.cover))
	}
	if pg.Total > 0 {
		v.From, v.To = (pg.PageNo-1)*listPageSize+1, (pg.PageNo-1)*listPageSize+len(pg.Rows)
	}
	v.Page = pg.PageNo
	if pg.PageNo > 1 {
		v.PrevURL = at(lq.Status, lq.View, pg.PageNo-1, f)
	}
	if pg.PageNo < pg.Pages {
		v.NextURL = at(lq.Status, lq.View, pg.PageNo+1, f)
	}
	v.PushURL = at(lq.Status, lq.View, pg.PageNo, f)
	v.ViewCardsURL = at(lq.Status, "cards", pg.PageNo, f)
	v.ViewTableURL = at(lq.Status, "table", pg.PageNo, f)
	v.Tabs = append(v.Tabs, tabView{Label: "All", Count: all, Href: at("all", lq.View, 1, f), Current: lq.Status == "" || lq.Status == "all"})
	for _, st := range listTabOrder {
		v.Tabs = append(v.Tabs, tabView{Label: statusLabel(k, st), Count: counts[st], Href: at(string(st), lq.View, 1, f),
			Current: string(st) == lq.Status, Status: string(st)})
	}
	// the kinds of a plugin with several (another kind starts without
	// filters); no Series tab
	if len(m.Kinds) > 1 {
		for _, mk := range m.Kinds {
			v.Kinds = append(v.Kinds, tabView{Label: mk.LabelPlural, Href: profileListURL(sub, m, mk.Key, "", lq.View, 1, listFilters{}),
				Current: mk.Key == k.Key})
		}
	}
	return v, nil
}

// profileSortOptions are the filter form's sort choices (recent activity,
// title, score, progress) and directions.
func profileSortOptions(f listFilters) (sorts, dirs []option) {
	cur := f.Sort
	if cur == string(library.SortUpdated) {
		cur = ""
	}
	for _, o := range []option{{Value: "", Label: "Recent activity"}, {Value: string(library.SortTitle), Label: "Title"},
		{Value: string(library.SortRating), Label: "Score"}, {Value: string(library.SortProgress), Label: "Progress"}} {
		o.Selected = o.Value == cur
		sorts = append(sorts, o)
	}
	for _, o := range []option{{Value: "", Label: "Default"}, {Value: "asc", Label: "Ascending"}, {Value: "desc", Label: "Descending"}} {
		o.Selected = o.Value == f.Dir
		dirs = append(dirs, o)
	}
	return sorts, dirs
}

// profileListQuery parses the request of a profile list page.
func profileListQuery(r *http.Request, m plugin.Manifest) listQuery {
	vals, err := url.ParseQuery(r.URL.RawQuery) // keeps the readable pairs
	lq := parseProfileQuery(m, vals)
	if err != nil {
		lq.Rejected = append(lq.Rejected, "(unreadable parameter)")
	}
	return lq
}

// getUserProfileList is a list page of /u/{username}, in the normal layout.
func (s *server) getUserProfileList(w http.ResponseWriter, r *http.Request) {
	sub, ok := s.userProfile(w, r)
	if !ok {
		return
	}
	m, ok := sub.manifest(r.PathValue("plugin"))
	if !ok {
		s.profileNotFound(w, r)
		return
	}
	v, err := s.buildProfileList(r.Context(), sub, m, profileListQuery(r, m))
	if err != nil {
		profileFailed(w, err)
		return
	}
	s.render(w, r, "profile_list", v)
}

// getLinkProfileList is a list page of /p/{token}, in the public layout.
func (s *server) getLinkProfileList(w http.ResponseWriter, r *http.Request) {
	sub, ok := s.linkProfile(w, r)
	if !ok {
		return
	}
	m, ok := sub.manifest(r.PathValue("plugin"))
	if !ok {
		s.profileGone(w, r)
		return
	}
	v, err := s.buildProfileList(r.Context(), sub, m, profileListQuery(r, m))
	if err != nil {
		profileFailed(w, err)
		return
	}
	s.renderPublic(w, r, http.StatusOK, "profile_list", v)
}
