package web

// Yearly goals. GET /goals lists the goals of one year (?year=, default the
// current year in the configured time zone) with their progress and the goal
// form; ?edit={id} fills the form with that goal. POST /goals creates a goal,
// or with id replaces one: year, what ("<metric>:<plugin>", an empty plugin
// for everything; the form offers only the metrics a scope allows), target
// and an optional label. POST /goals/{id}/delete deletes one. Both answer
// with a redirect to the goal's year (POST-redirect-GET); a refused goal
// renders the page again with 422. The home page shows the current year's
// goals and the statistics page the goals of a selected calendar year.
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

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/numfmt"
	"github.com/allister/allister/internal/stats"
)

// goalView is one goal with its progress. Progress is "<n> of <target>"
// ("" when it could not be computed); Pct is the bar's width (0-100).
type goalView struct {
	ID                 int64
	Title, Scope       string
	Progress           string
	Pct                int
	Reached            bool
	EditURL, DeleteURL string
}

// goalList is the goal list partial: the goals of one year, with the edit
// and delete controls on the goals page. TooMany: the library is too large
// to compute progress.
type goalList struct {
	Year     int
	Goals    []goalView
	Controls bool
	TooMany  bool
	// EditURL is the goals page of the year (home and statistics link it).
	EditURL string
}

// goalChoice is one option of the form's "what" select, grouped per scope.
type goalChoice struct {
	Value, Label string
	Selected     bool
}

type goalGroup struct {
	Label   string
	Choices []goalChoice
}

// goalsPage is the data of goals.html.
type goalsPage struct {
	Year             int
	PrevURL, NextURL string
	List             goalList
	// the form: EditID is the goal being edited (0 for a new one)
	EditID                      int64
	FormYear, Target, FormLabel string
	Groups                      []goalGroup
	Error, CancelURL            string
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
// every enabled plugin in registry order. selected is the chosen value; when
// it is a metric no scope offers (a stored goal its plugin no longer
// supports), it is added, selected and marked, so saving the form never
// silently changes it (the save still refuses it).
func (s *server) goalChoices(ctx context.Context, selected string) []goalGroup {
	group := func(label, pluginID string) goalGroup {
		g := goalGroup{Label: label}
		unit := s.libFor(ctx).GoalUnitLabel(pluginID)
		for _, metric := range s.libFor(ctx).GoalMetrics(pluginID) {
			v := metric + ":" + pluginID
			g.Choices = append(g.Choices, goalChoice{Value: v, Label: goalMetricName(metric, unit), Selected: v == selected})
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
	missing := goalChoice{Value: selected, Label: name + " (not available)", Selected: true}
	if i := slices.Index(ids, pluginID); i >= 0 {
		out[i].Choices = append(out[i].Choices, missing)
		return out
	}
	return append(out, goalGroup{Label: s.goalScope(pluginID), Choices: []goalChoice{missing}})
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
	target := strconv.Itoa(g.Target)
	switch g.Metric {
	case library.GoalHours:
		return numfmt.Hours(p*3600) + " of " + target + "h"
	case library.GoalUnits:
		return fmtNum(p) + " of " + target
	}
	return strconv.FormatInt(int64(p), 10) + " of " + target
}

// goalList builds the list of the visible goals of the year that keep
// passes (nil keeps all). A library over the statistics row cap lists the
// goals without progress.
func (s *server) goalList(ctx context.Context, year int, keep func(library.Goal) bool) (goalList, error) {
	gl := goalList{Year: year, EditURL: goalsURL(year)}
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
	loc := s.location(ctx)
	for _, g := range goals {
		gl.Goals = append(gl.Goals, s.goalView(ctx, g, inputs, year, loc, !gl.TooMany))
	}
	return gl, nil
}

// goalView is one goal of year with its controls' links and, with progress
// set, its progress over inputs (which must hold every enabled kind the goal
// covers, unfiltered).
func (s *server) goalView(ctx context.Context, g library.Goal, inputs []stats.Input, year int, loc *time.Location, progress bool) goalView {
	id := strconv.FormatInt(g.ID, 10)
	v := goalView{ID: g.ID, Title: goalTitle(g, s.libFor(ctx).GoalUnitLabel(g.PluginID), s.libFor(ctx).GoalUnitSingular(g.PluginID)), Scope: s.goalScope(g.PluginID),
		EditURL: goalsURL(year) + "&edit=" + id + "#goal-form", DeleteURL: "/goals/" + id + "/delete"}
	if progress {
		p, reached := stats.GoalProgress(g, inputs, year, loc)
		v.Progress = goalProgressText(g, p)
		v.Reached = reached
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

// renderGoals renders the goals page of year with the form f.
func (s *server) renderGoals(w http.ResponseWriter, r *http.Request, status, year int, f goalForm) {
	list, err := s.goalList(r.Context(), year, nil)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	list.Controls = true
	p := goalsPage{Year: year, List: list, EditID: f.id, FormYear: f.year, Target: f.target, FormLabel: f.label,
		Groups: s.goalChoices(r.Context(), f.what), Error: f.err, CancelURL: goalsURL(year)}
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
		year = s.currentYear(r.Context())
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
		}
		f = goalForm{id: g.ID, year: strconv.Itoa(g.Year), what: g.Metric + ":" + g.PluginID, target: strconv.Itoa(g.Target), label: g.Label}
	}
	s.renderGoals(w, r, http.StatusOK, year, f)
}

func (s *server) postGoal(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	f := goalForm{year: r.PostFormValue("year"), what: r.PostFormValue("what"), target: r.PostFormValue("target"), label: r.PostFormValue("label")}
	if raw := r.PostFormValue("id"); raw != "" {
		id, ok := formItemID(raw)
		if !ok {
			s.goalNotFound(w, r)
			return
		}
		f.id = id
	}
	page, ok := goalYear(f.year)
	if !ok {
		page = s.currentYear(r.Context())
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

// homeGoals is the home page's goal list: the current year's goals in the
// configured time zone.
func (s *server) homeGoals(ctx context.Context) (goalList, error) {
	return s.goalList(ctx, s.currentYear(ctx), nil)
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
	gl, err := s.goalList(ctx, year, keep)
	if err != nil {
		return nil, err
	}
	if len(gl.Goals) == 0 {
		return nil, nil
	}
	return &gl, nil
}
