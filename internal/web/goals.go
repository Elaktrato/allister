package web

// Yearly goals. GET /goals shows the goals of one year (?year=, default
// goalsYear) as cards with their progress and pace, and the goal form;
// ?edit={id} fills the form with that goal. POST /goals creates a goal, or
// with id replaces one: year, scope (a plugin, empty for everything) with
// metric.<scope> (one radio group per scope, so the form works without
// JavaScript) or both as what ("<metric>:<plugin>"), target and an optional
// label. A year before the current one is closed: its goals are shown and can
// be deleted, but none is added, changed or moved there.
// POST /goals/{id}/delete deletes one. Both answer with a redirect to the
// goal's year (POST-redirect-GET); a refused goal renders the page again with
// 422. The home page shows the goals of goalsYear and the statistics page
// those of a selected calendar year.
// Progress comes from internal/stats with the statistics page's rules; goals
// of a disabled or removed plugin are hidden (library.Goals).

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/numfmt"
	"github.com/allister/allister/internal/stats"
)

// goalView is one goal with its progress. Progress is "<n> of <target>"
// ("" when it could not be computed); Pct is the ring's fill (0-100).
type goalView struct {
	ID                 int64
	Title, Scope       string
	Icon               string // the scope's icon
	Hue                int    // the card's colour (review_hue), 1 once reached
	Progress           string
	Pct                int
	Reached            bool
	Pace               goalPace
	Covers             []goalCover // the newest entries that count
	EditURL, DeleteURL string
}

// goalCover is one counted entry with a cover.
type goalCover struct{ Src, Title, Href string }

// goalPace compares a goal's progress with the part of its year that has
// passed. Key is reached, ahead, on, behind, upcoming (the year has not
// started) or missed (the year is over); Left is what is missing ("" once
// reached).
type goalPace struct{ Key, Text, Left string }

// goalList is the goal partials' data: the goals of one year. TooMany: the
// library is too large to compute progress.
type goalList struct {
	Year    int
	Goals   []goalView
	Clock   goalClock
	TooMany bool
	// Closed: the year is over, its goals can no longer be edited.
	Closed bool
	// Reached counts the reached goals; Pct is their average fill.
	Reached, Pct int
	// EditURL is the goals page of the year (home and statistics link it).
	EditURL string
}

// goalCard is one goal for the ring and card partials (the goalCard template
// function): Mark and Closed are its list's.
type goalCard struct {
	Goal   goalView
	Mark   int
	Closed bool
}

// goalClock places now in a goal year. Mark is the percentage of the year
// that has passed while it runs (-1 otherwise: no mark on the rings); Text
// says how much is left.
type goalClock struct {
	Upcoming, Over bool
	Elapsed        float64 // 0 to 1
	Mark           int
	DaysLeft       int // today included, while the year runs
	Text           string
}

// goalChoice is one metric tile of the form; Picks are the suggested targets
// and Unit is put behind a number of it ("h" for hours).
type goalChoice struct {
	Value, Label, Hint, Icon string
	Picks, Unit              string
	Selected                 bool
}

// goalGroup is one scope tile of the form with its metric tiles.
type goalGroup struct {
	PluginID, Label, Icon string
	Hue                   int
	Selected              bool
	Choices               []goalChoice
}

// goalYearChoice is one year the form offers; Days is how much of it is left.
type goalYearChoice struct {
	Year, Days int
	Selected   bool
}

// goalCoverLimit is how many covers a card of the goals page shows.
const goalCoverLimit = 5

// goalsPage is the data of goals.html.
type goalsPage struct {
	Year             int
	PrevURL, NextURL string
	List             goalList
	// the form: EditID is the goal being edited (0 for a new one)
	EditID            int64
	Target, FormLabel string
	Years             []goalYearChoice
	Groups            []goalGroup
	Error, CancelURL  string
}

func goalsURL(year int) string { return "/goals?year=" + strconv.Itoa(year) }

func (s *server) mountGoals(mux *routeMux) {
	mux.HandleFunc("GET /goals", s.getGoals)
	mux.HandleFunc("POST /goals", s.postGoal)
	mux.HandleFunc("POST /goals/{id}/delete", s.postGoalDelete)
}

// currentYear is the current calendar year in the configured time zone.
func (s *server) currentYear(ctx context.Context) int {
	return s.now().In(s.location(ctx)).Year()
}

// goalsYear is the year the home page and the goals page show by default: the
// current one, or the next one when only that has goals (they are often set
// before the year starts).
func (s *server) goalsYear(ctx context.Context) (int, error) {
	year := s.currentYear(ctx)
	for _, y := range []int{year, year + 1} {
		goals, err := s.libFor(ctx).Goals(ctx, y)
		if err != nil {
			return year, err
		}
		if len(goals) > 0 {
			return y, nil
		}
	}
	return year, nil
}

// clockOf places now (in the configured zone) in year.
func clockOf(now time.Time, year int) goalClock {
	switch {
	case year < now.Year():
		return goalClock{Over: true, Elapsed: 1, Mark: -1, Text: strconv.Itoa(year) + " is over"}
	case year > now.Year()+1:
		return goalClock{Upcoming: true, Mark: -1, Text: "Starts on 1 January " + strconv.Itoa(year)}
	}
	total := time.Date(now.Year(), time.December, 31, 0, 0, 0, 0, time.UTC).YearDay()
	left := total - now.YearDay() + 1
	if year > now.Year() {
		return goalClock{Upcoming: true, Mark: -1, Text: "Starts in " + countDays(left)}
	}
	elapsed := float64(now.YearDay()-1) / float64(total)
	return goalClock{Elapsed: elapsed, Mark: int(elapsed * 100), DaysLeft: left, Text: countDays(left) + " left"}
}

func countDays(n int) string {
	if n == 1 {
		return "1 day"
	}
	return strconv.Itoa(n) + " days"
}

// goalAmount is a number of the goal's metric ("3", "2h 30m").
func goalAmount(metric string, n float64) string {
	switch metric {
	case library.GoalHours:
		return numfmt.Hours(n * 3600)
	case library.GoalUnits:
		return fmtNum(n)
	}
	return strconv.FormatInt(int64(n), 10)
}

// goalPaceOf compares progress p with an even pace through the year. Less
// than one whole entry, unit or hour off is on pace.
func goalPaceOf(g library.Goal, p float64, c goalClock) goalPace {
	target := float64(g.Target)
	if p >= target {
		return goalPace{Key: "reached", Text: "Reached"}
	}
	left := goalAmount(g.Metric, target-p)
	switch {
	case c.Over:
		return goalPace{Key: "missed", Text: "Not reached", Left: left + " short"}
	case c.Upcoming:
		return goalPace{Key: "upcoming", Text: "Not started", Left: left + " to go"}
	}
	pace := goalPace{Key: "on", Text: "On pace", Left: left + " to go"}
	if off := math.Trunc(p - target*c.Elapsed); off >= 1 {
		pace.Key, pace.Text = "ahead", goalAmount(g.Metric, off)+" ahead"
	} else if off <= -1 {
		pace.Key, pace.Text = "behind", goalAmount(g.Metric, -off)+" behind"
	}
	return pace
}

// goalYear parses a year of 1..9999.
func goalYear(raw string) (int, bool) {
	y, err := strconv.Atoi(strings.TrimSpace(raw))
	return y, err == nil && y >= 1 && y <= 9999
}

func (s *server) goalNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such goal.", "")
}

// goalMetricName is a metric's name in the form.
func goalMetricName(metric, unit string) string {
	switch metric {
	case library.GoalFinished:
		return "Finished entries"
	case library.GoalHours:
		return "Hours"
	case library.GoalUnits:
		return unit
	case library.GoalBacklog:
		return "Finished from the backlog"
	}
	return metric
}

// goalMetricTile describes a metric in the form: what it counts, its icon,
// suggested targets and the unit behind a number.
func goalMetricTile(metric string) (hint, icon, picks, unit string) {
	switch metric {
	case library.GoalHours:
		return "Time spent on what you finish", "schedule", "25,50,100,200,365", "h"
	case library.GoalUnits:
		return "Added up over what you finish", "stacks", "100,500,1000,2500,5000", ""
	case library.GoalBacklog:
		return "Added before 1 January, finished in the year", "inventory_2", "3,5,10,12,24", ""
	}
	return "Everything you finish in the year", "task_alt", "5,10,12,24,52", ""
}

// goalScopeLook is a scope's icon and colour: everything has its own, the
// plugins take turns. Hue 1 (the success colour) is left for reached goals.
func (s *server) goalScopeLook(pluginID string) (icon string, hue int) {
	if pluginID == "" {
		return "all_inclusive", 0
	}
	for i, m := range s.deps.Registry.Manifests() {
		if m.ID == pluginID {
			if m.Icon != "" {
				return m.Icon, []int{2, 3, 0}[i%3]
			}
			return "category", []int{2, 3, 0}[i%3]
		}
	}
	return "category", 0
}

// goalTitle is the goal's label, or a description from its target and
// metric. unit and one are the plugin's plural and singular unit labels,
// used as the plugin wrote them (one "" when it has none).
func goalTitle(g library.Goal, unit, one string) string {
	if g.Label != "" {
		return g.Label
	}
	n := strconv.Itoa(g.Target)
	switch g.Metric {
	case library.GoalFinished:
		if g.Target == 1 {
			return n + " finished entry"
		}
		return n + " finished entries"
	case library.GoalHours:
		if g.Target == 1 {
			return n + " hour"
		}
		return n + " hours"
	case library.GoalUnits:
		if g.Target == 1 && one != "" {
			return n + " " + one
		}
		return n + " " + unit
	case library.GoalBacklog:
		return n + " finished from the backlog"
	}
	return n
}

// goalScope names a goal's scope: the plugin's name or "Everything".
func (s *server) goalScope(pluginID string) string {
	if pluginID == "" {
		return "Everything"
	}
	if m, ok := s.deps.Registry.Manifest(pluginID); ok && m.Name != "" {
		return m.Name
	}
	return pluginID
}

// goalChoices groups the metrics each scope offers: everything first, then
// every enabled plugin in registry order. Exactly one scope is selected, and
// one metric in each. selected is the chosen value; when
// it is a metric no scope offers (a stored goal its plugin no longer
// supports), it is added, selected and marked, so saving the form never
// silently changes it (the save still refuses it).
func (s *server) goalChoices(ctx context.Context, selected string) []goalGroup {
	out := s.goalScopes(ctx, selected)
	scope := 0
	for i := range out {
		choices := out[i].Choices
		if slices.ContainsFunc(choices, func(c goalChoice) bool { return c.Selected }) {
			scope = i
		} else {
			choices[0].Selected = true
		}
	}
	out[scope].Selected = true
	return out
}

// goalScopes is goalChoices with only the chosen value selected.
func (s *server) goalScopes(ctx context.Context, selected string) []goalGroup {
	choice := func(metric, pluginID, label string) goalChoice {
		c := goalChoice{Value: metric, Label: label, Selected: metric+":"+pluginID == selected}
		c.Hint, c.Icon, c.Picks, c.Unit = goalMetricTile(metric)
		return c
	}
	group := func(label, pluginID string) goalGroup {
		g := goalGroup{PluginID: pluginID, Label: label}
		g.Icon, g.Hue = s.goalScopeLook(pluginID)
		unit := s.libFor(ctx).GoalUnitLabel(pluginID)
		for _, metric := range s.libFor(ctx).GoalMetrics(pluginID) {
			g.Choices = append(g.Choices, choice(metric, pluginID, goalMetricName(metric, unit)))
		}
		return g
	}
	out := []goalGroup{group("Everything", "")}
	ids := []string{""}
	for _, m := range s.enabledManifests(ctx) {
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, group(name, m.ID))
		ids = append(ids, m.ID)
	}
	for _, g := range out {
		for _, c := range g.Choices {
			if c.Selected {
				return out
			}
		}
	}
	metric, pluginID, ok := strings.Cut(selected, ":")
	if !ok || !slices.Contains([]string{library.GoalFinished, library.GoalHours, library.GoalUnits, library.GoalBacklog}, metric) {
		return out
	}
	name := goalMetricName(metric, s.libFor(ctx).GoalUnitLabel(pluginID))
	if name == "" {
		name = "Units"
	}
	missing := choice(metric, pluginID, name+" (not available)")
	if i := slices.Index(ids, pluginID); i >= 0 {
		out[i].Choices = append(out[i].Choices, missing)
		return out
	}
	g := goalGroup{PluginID: pluginID, Label: s.goalScope(pluginID), Choices: []goalChoice{missing}}
	g.Icon, g.Hue = s.goalScopeLook(pluginID)
	return append(out, g)
}

// goalInputs loads the statistics inputs of the enabled kinds the goals
// cover (every kind when a goal covers everything), unfiltered.
func (s *server) goalInputs(ctx context.Context, goals []library.Goal) ([]stats.Input, error) {
	want := map[string]bool{}
	all := false
	for _, g := range goals {
		want[g.PluginID] = true
		all = all || g.PluginID == ""
	}
	var inputs []stats.Input
	for _, sk := range s.statsScope(ctx) {
		if !all && !want[sk.PluginID] {
			continue
		}
		rows, err := s.libFor(ctx).StatsRows(ctx, library.Query{PluginID: sk.PluginID, Kind: sk.Kind.Key}, s.titleLang(ctx, sk.Manifest))
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, stats.Input{PluginID: sk.PluginID, Kind: sk.Kind, Rows: rows})
	}
	return inputs, nil
}

// goalProgressText is "<progress> of <target>" in the statistics page's
// formats: hours as a time without days, like the target ("30h 12m of 50h", whole minutes rounded down, so a
// goal never looks reached before it is), units as its unit numbers and the
// counts as whole numbers.
func goalProgressText(g library.Goal, p float64) string {
	text := goalAmount(g.Metric, p) + " of " + strconv.Itoa(g.Target)
	if g.Metric == library.GoalHours {
		text += "h"
	}
	return text
}

// goalList builds the list of the visible goals of the year that keep
// passes (nil keeps all), each with the covers of up to maxCovers counted
// entries. A library over the statistics row cap lists the goals without
// progress.
func (s *server) goalList(ctx context.Context, year int, keep func(library.Goal) bool, maxCovers int) (goalList, error) {
	loc := s.location(ctx)
	clock := clockOf(s.now().In(loc), year)
	gl := goalList{Year: year, Clock: clock, Closed: clock.Over, EditURL: goalsURL(year)}
	all, err := s.libFor(ctx).Goals(ctx, year)
	if err != nil {
		return gl, err
	}
	var goals []library.Goal
	for _, g := range all {
		if keep == nil || keep(g) {
			goals = append(goals, g)
		}
	}
	if len(goals) == 0 {
		return gl, nil
	}
	inputs, err := s.goalInputs(ctx, goals)
	switch {
	case errors.Is(err, library.ErrTooManyRows):
		gl.TooMany = true
	case err != nil:
		return gl, err
	}
	sum := 0
	for _, g := range goals {
		v := s.goalView(ctx, g, inputs, year, loc, !gl.TooMany)
		if !gl.TooMany && maxCovers > 0 {
			v.Covers = s.goalCovers(g, inputs, year, loc, maxCovers)
		}
		if v.Reached {
			gl.Reached++
		}
		sum += v.Pct
		gl.Goals = append(gl.Goals, v)
	}
	gl.Pct = sum / len(goals)
	return gl, nil
}

// goalCovers are the covers of the newest limit entries that count towards g;
// entries without a cover are left out.
func (s *server) goalCovers(g library.Goal, inputs []stats.Input, year int, loc *time.Location, limit int) []goalCover {
	var out []goalCover
	for _, row := range stats.GoalEntries(g, inputs, year, loc) {
		src := covers.Src(row.Item.CoverPath)
		m, ok := s.deps.Registry.Manifest(row.Item.PluginID)
		if src == "" || !ok {
			continue
		}
		out = append(out, goalCover{Src: src, Title: row.Title, Href: itemURL(m, row.Item.Source, row.Item.SourceID, row.Item.Kind)})
		if len(out) == limit {
			break
		}
	}
	return out
}

// goalView is one goal of year with its controls' links and, with progress
// set, its progress over inputs (which must hold every enabled kind the goal
// covers, unfiltered).
func (s *server) goalView(ctx context.Context, g library.Goal, inputs []stats.Input, year int, loc *time.Location, progress bool) goalView {
	id := strconv.FormatInt(g.ID, 10)
	v := goalView{ID: g.ID, Title: goalTitle(g, s.libFor(ctx).GoalUnitLabel(g.PluginID), s.libFor(ctx).GoalUnitSingular(g.PluginID)), Scope: s.goalScope(g.PluginID),
		EditURL: goalsURL(year) + "&edit=" + id + "#goal-form", DeleteURL: "/goals/" + id + "/delete"}
	v.Icon, v.Hue = s.goalScopeLook(g.PluginID)
	if progress {
		p, reached := stats.GoalProgress(g, inputs, year, loc)
		v.Progress = goalProgressText(g, p)
		v.Reached = reached
		v.Pace = goalPaceOf(g, p, clockOf(s.now().In(loc), year))
		if reached {
			v.Hue = 1
		}
		v.Pct = int(math.Min(100, math.Floor(p*100/float64(g.Target))))
	}
	return v
}

// goalForm is the typed state of the goal form.
type goalForm struct {
	id                 int64
	year, what, target string
	label, err         string
}

// goalYears are the years the form offers: the current and the next one, and
// a later chosen year.
func (s *server) goalYears(ctx context.Context, chosen string) []goalYearChoice {
	now := s.now().In(s.location(ctx))
	years := []int{now.Year(), now.Year() + 1}
	sel, ok := goalYear(chosen)
	if !ok || sel < years[0] {
		sel = years[0]
	}
	if sel > years[1] {
		years = append(years, sel)
	}
	var out []goalYearChoice
	for _, y := range years {
		days := 365
		if y == years[0] {
			days = clockOf(now, y).DaysLeft
		}
		out = append(out, goalYearChoice{Year: y, Days: days, Selected: y == sel})
	}
	return out
}

// renderGoals renders the goals page of year with the form f.
func (s *server) renderGoals(w http.ResponseWriter, r *http.Request, status, year int, f goalForm) {
	list, err := s.goalList(r.Context(), year, nil, goalCoverLimit)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	p := goalsPage{Year: year, List: list, EditID: f.id, Target: f.target, FormLabel: f.label,
		Years: s.goalYears(r.Context(), f.year), Groups: s.goalChoices(r.Context(), f.what), Error: f.err, CancelURL: goalsURL(year)}
	if year > 1 {
		p.PrevURL = goalsURL(year - 1)
	}
	if year < 9999 {
		p.NextURL = goalsURL(year + 1)
	}
	s.renderStatus(w, r, status, "goals", p)
}

func (s *server) getGoals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	year, ok := goalYear(q.Get("year"))
	if !ok {
		var err error
		if year, err = s.goalsYear(r.Context()); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	f := goalForm{year: strconv.Itoa(year), what: library.GoalFinished + ":"}
	if raw := q.Get("edit"); raw != "" {
		id, ok := formItemID(raw)
		if !ok {
			s.goalNotFound(w, r)
			return
		}
		g, err := s.libFor(r.Context()).Goal(r.Context(), id)
		switch {
		case errors.Is(err, library.ErrNoGoal):
			s.goalNotFound(w, r)
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		case g.Year < s.currentYear(r.Context()):
			// closed: its year is shown without the form
			http.Redirect(w, r, goalsURL(g.Year), http.StatusSeeOther)
			return
		}
		f = goalForm{id: g.ID, year: strconv.Itoa(g.Year), what: g.Metric + ":" + g.PluginID, target: strconv.Itoa(g.Target), label: g.Label}
	}
	s.renderGoals(w, r, http.StatusOK, year, f)
}

func (s *server) postGoal(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	what := r.PostFormValue("what")
	if what == "" {
		scope := r.PostFormValue("scope")
		if metric := r.PostFormValue("metric." + scope); metric != "" {
			what = metric + ":" + scope
		}
	}
	f := goalForm{year: r.PostFormValue("year"), what: what, target: r.PostFormValue("target"), label: r.PostFormValue("label")}
	if raw := r.PostFormValue("id"); raw != "" {
		id, ok := formItemID(raw)
		if !ok {
			s.goalNotFound(w, r)
			return
		}
		f.id = id
	}
	current := s.currentYear(r.Context())
	page, ok := goalYear(f.year)
	if !ok || page < current { // a closed year has no form to answer in
		page = current
	}
	refuse := func(msg string) {
		f.err = msg
		s.renderGoals(w, r, http.StatusUnprocessableEntity, page, f)
	}
	year, err := strconv.Atoi(strings.TrimSpace(f.year))
	if err != nil {
		refuse("Year must be a whole number.")
		return
	}
	if year < current {
		refuse(strconv.Itoa(year) + " is over. Goals can only be set for " + strconv.Itoa(current) + " or later.")
		return
	}
	if f.id != 0 {
		old, err := s.libFor(r.Context()).Goal(r.Context(), f.id)
		switch {
		case errors.Is(err, library.ErrNoGoal):
			s.goalNotFound(w, r)
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		case old.Year < current:
			f.id = 0
			refuse("That goal is from " + strconv.Itoa(old.Year) + ", which is over, so it can no longer be changed.")
			return
		}
	}
	target, err := strconv.Atoi(strings.TrimSpace(f.target))
	if err != nil {
		refuse("Target must be a whole number of at least 1.")
		return
	}
	metric, pluginID, ok := strings.Cut(f.what, ":")
	if !ok {
		refuse("Choose what the goal counts.")
		return
	}
	g, err := s.libFor(r.Context()).SaveGoal(r.Context(), library.Goal{ID: f.id, Year: year, PluginID: pluginID, Metric: metric, Target: target, Label: f.label})
	switch {
	case errors.Is(err, library.ErrNoGoal):
		s.goalNotFound(w, r)
	case errors.Is(err, library.ErrInvalid):
		refuse(invalidMessage(err))
	case err != nil:
		s.internalError(w, r, err)
	default:
		http.Redirect(w, r, goalsURL(g.Year), http.StatusSeeOther)
	}
}

func (s *server) postGoalDelete(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	id, ok := formItemID(r.PathValue("id"))
	if !ok {
		s.goalNotFound(w, r)
		return
	}
	g, err := s.libFor(r.Context()).Goal(r.Context(), id)
	if err == nil {
		err = s.libFor(r.Context()).DeleteGoal(r.Context(), id)
	}
	switch {
	case errors.Is(err, library.ErrNoGoal):
		s.goalNotFound(w, r)
	case err != nil:
		s.internalError(w, r, err)
	default:
		// the button asks first (hx-confirm); htmx gets HX-Redirect
		s.redirectAfterAdd(w, r, goalsURL(g.Year))
	}
}

// homeGoals is the home page's goal list: the goals of goalsYear.
func (s *server) homeGoals(ctx context.Context) (goalList, error) {
	year, err := s.goalsYear(ctx)
	if err != nil {
		return goalList{}, err
	}
	return s.goalList(ctx, year, nil, 0)
}

// statsYear reports the calendar year the statistics period selects: a
// range from 1 January to 31 December of one year.
func statsYear(q statsQuery) (int, bool) {
	if q.From == nil || q.To == nil {
		return 0, false
	}
	y := q.From.Year()
	jan1 := time.Date(y, time.January, 1, 0, 0, 0, 0, time.UTC)
	dec31 := time.Date(y, time.December, 31, 0, 0, 0, 0, time.UTC)
	return y, dayOf(*q.From).Equal(jan1) && dayOf(*q.To).Equal(dec31)
}

// statsGoals is the statistics page's goal list: the goals of the selected
// calendar year, of the selected kind's plugin only when one is selected.
func (s *server) statsGoals(ctx context.Context, q statsQuery) (*goalList, error) {
	year, ok := statsYear(q)
	if !ok {
		return nil, nil
	}
	var keep func(library.Goal) bool
	if q.Media != statsAll {
		p, _, _ := strings.Cut(q.Media, "/")
		keep = func(g library.Goal) bool { return g.PluginID == p }
	}
	gl, err := s.goalList(ctx, year, keep, 0)
	if err != nil {
		return nil, err
	}
	if len(gl.Goals) == 0 {
		return nil, nil
	}
	return &gl, nil
}
