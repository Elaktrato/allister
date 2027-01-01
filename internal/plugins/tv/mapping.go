package tv

import (
	"maps"
	"slices"

	"github.com/allister/allister/internal/plugin"
)

const (
	maxTitleRunes = 300
	maxTextRunes  = 20000
	maxTermRunes  = 60
	maxNameRunes  = 300
	maxIDRunes    = 100
	maxGenres     = 50
	maxTags       = 100
	maxCredits    = 500
	maxRecs       = 20
	maxSeasons    = 1000
)

// showRecord is the source-neutral shape the TV sources map into.
type showRecord struct {
	Source, ID            string
	Titles                []plugin.Title
	Fields                map[string]plugin.FieldValue
	CoverURL, ExternalURL string
	ExternalIDs           map[string]string
	Genres                []string
	Tags                  []plugin.Tag
	Credits               []plugin.Credit
	Recommendations       []plugin.ItemSummary
	// Seasons are the episode counts by season number.
	Seasons map[int]int
}

// showData maps a source record to the contract's Show item.
func showData(r showRecord) plugin.ItemData {
	d := plugin.ItemData{
		ItemSummary: plugin.ItemSummary{
			Source:   plugin.SingleLine(r.Source, maxIDRunes),
			ID:       plugin.SingleLine(r.ID, maxIDRunes),
			Kind:     KindShow,
			Titles:   showTitles(r.Titles),
			Fields:   map[string]plugin.FieldValue{},
			CoverURL: plugin.HTTPSURL(r.CoverURL),
		},
		ExternalURL: plugin.HTTPSURL(r.ExternalURL),
		Genres:      plugin.CleanTerms(r.Genres, maxTermRunes, maxGenres),
		Tags:        plugin.CleanTags(r.Tags, maxTermRunes, maxTags),
		Groups:      seasonGroups(r.Seasons),
	}
	for key, value := range r.Fields {
		if key = plugin.SingleLine(key, 40); key == "" {
			continue
		}
		switch {
		case value.Text != "":
			if key == "synopsis" {
				d.Fields[key] = plugin.FieldValue{Text: plugin.MultiLine(value.Text, maxTextRunes)}
			} else {
				d.Fields[key] = plugin.FieldValue{Text: plugin.SingleLine(value.Text, maxTextRunes)}
			}
		case value.Num != nil:
			n := *value.Num
			d.Fields[key] = plugin.FieldValue{Num: &n}
		case value.Date != nil:
			day := plugin.DateOnly(*value.Date)
			d.Fields[key] = plugin.FieldValue{Date: &day}
		}
	}
	for typ, value := range r.ExternalIDs {
		typ, value = plugin.SingleLine(typ, 40), plugin.SingleLine(value, maxIDRunes)
		if typ == "" || value == "" {
			continue
		}
		if d.ExternalIDs == nil {
			d.ExternalIDs = map[string]string{}
		}
		d.ExternalIDs[typ] = value
	}
	return d
}

// seasonGroups returns the seasons that have episodes, by number. Specials
// (season 0) are left out, as in the episode total.
func seasonGroups(seasons map[int]int) []plugin.GroupCount {
	var out []plugin.GroupCount
	for _, n := range slices.Sorted(maps.Keys(seasons)) {
		if n >= 1 && seasons[n] >= 1 && len(out) < maxSeasons {
			out = append(out, plugin.GroupCount{Number: n, Units: seasons[n]})
		}
	}
	return out
}

func showTitles(ts []plugin.Title) []plugin.Title {
	var out []plugin.Title
	for _, t := range ts {
		text := plugin.SingleLine(t.Text, maxTitleRunes)
		lang := plugin.SingleLine(t.Lang, 20)
		if text == "" || lang == "" {
			continue
		}
		out = append(out, plugin.Title{Lang: lang, Text: text})
	}
	return out
}

func showCredits(cs []plugin.Credit) []plugin.Credit {
	out := make([]plugin.Credit, 0, len(cs))
	for _, c := range cs {
		role := plugin.SingleLine(c.Role, 40)
		name := plugin.SingleLine(c.Person.Name, maxNameRunes)
		id := plugin.SingleLine(c.Person.ID, maxIDRunes)
		if role == "" || name == "" || id == "" || len(out) == maxCredits {
			continue
		}
		credit := plugin.Credit{Role: role, Detail: plugin.SingleLine(c.Detail, 100), Person: plugin.PersonRef{
			ID: id, Name: name, ImageURL: plugin.HTTPSURL(c.Person.ImageURL), URL: plugin.HTTPSURL(c.Person.URL),
		}}
		if c.With != nil {
			wname := plugin.SingleLine(c.With.Name, maxNameRunes)
			wid := plugin.SingleLine(c.With.ID, maxIDRunes)
			if wname != "" && wid != "" {
				credit.With = &plugin.PersonRef{ID: wid, Name: wname, ImageURL: plugin.HTTPSURL(c.With.ImageURL), URL: plugin.HTTPSURL(c.With.URL)}
				credit.WithRole = plugin.SingleLine(c.WithRole, 40)
			}
		}
		out = append(out, credit)
	}
	return out
}

func showRecommendations(rs []plugin.ItemSummary) []plugin.ItemSummary {
	out := make([]plugin.ItemSummary, 0, len(rs))
	for _, r := range rs {
		if len(out) == maxRecs {
			break
		}
		r.Source = plugin.SingleLine(r.Source, maxIDRunes)
		r.ID = plugin.SingleLine(r.ID, maxIDRunes)
		r.Kind = KindShow
		r.Titles = showTitles(r.Titles)
		r.CoverURL = plugin.HTTPSURL(r.CoverURL)
		if r.Source == "" || r.ID == "" || len(r.Titles) == 0 {
			continue
		}
		out = append(out, r)
	}
	return out
}
