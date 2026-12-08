package plugin

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxUnitRunes is the longest FieldDef.Unit; maxIDLabelRunes the longest
// ImporterInfo.ExternalIDLabel; maxUnmatchedNoteRunes the longest
// ImporterInfo.UnmatchedNote; maxKeyFields the most named credential fields
// one source may declare.
const (
	maxUnitRunes          = 20
	maxIDLabelRunes       = 40
	maxUnmatchedNoteRunes = 200
	maxColumnLabelRunes   = 40
	maxKeyLabelRunes      = 40
	maxKeyHelpRunes       = 200
	maxKeyFieldLabelRunes = 40
	maxKeyFields          = 4
	maxStatsLabelRunes    = 40
)

var (
	// idRe: plugin, kind, source, importer and exporter ids are lower-case
	// slugs: letters, digits and "-", 1 to 32 characters, starting with a letter.
	idRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// keyRe: field and progress keys.
	keyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	// iconRe: a Manifest.Icon (an icon name, empty allowed separately).
	iconRe = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)
)

// reservedIDs are first URL segments owned by the core (a web test checks
// that every core route's first segment is here).
var reservedIDs = map[string]bool{
	"list": true, "people": true, "settings": true, "covers": true,
	"static": true, "healthz": true, "api": true, "version": true, "lists": true,
	"goals": true, "review": true, "stats": true, "calendar": true, "fonts": true,
	"login": true, "logout": true, "invite": true, "u": true, "p": true,
}

// reservedSourceIDs are the core's segments right after a plugin's prefix
// (/{plugin}/manual/..., /{plugin}/export/..., /{plugin}/search): a source
// with such an id would be shadowed by them under /{plugin}/{source}/{id}.
var reservedSourceIDs = map[string]bool{"manual": true, "export": true, "search": true, "series": true, "attention": true}

type problems struct{ list []error }

func (p *problems) add(path, format string, args ...any) {
	p.list = append(p.list, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, args...)))
}

// Validate checks a manifest against the contract. It returns one error that
// lists every problem found (joined by newlines), each prefixed with its path,
// for example `kinds[0].fields[2].key: duplicate "year"`. It returns nil when
// the manifest is valid.
func Validate(m Manifest) error {
	var p problems
	if m.ContractVersion != ContractVersion {
		p.add("contract_version", "plugin speaks contract %d, core speaks %d", m.ContractVersion, ContractVersion)
	}
	switch {
	case !idRe.MatchString(m.ID):
		p.add("id", "%q is not a valid slug (lower-case letters, digits and -, 1 to 32 characters, starting with a letter)", m.ID)
	case reservedIDs[m.ID]:
		p.add("id", "%q is reserved by the core", m.ID)
	}
	if m.Name == "" {
		p.add("name", "required")
	}
	if m.Icon != "" && !iconRe.MatchString(m.Icon) {
		p.add("icon", "%q is not an icon name (lower-case letters, digits and _, 1 to 40 characters)", m.Icon)
	}
	if len(m.Kinds) == 0 {
		p.add("kinds", "at least one kind required")
	}
	seenKind := map[string]bool{}
	for i, k := range m.Kinds {
		path := fmt.Sprintf("kinds[%d]", i)
		if !idRe.MatchString(k.Key) {
			p.add(path+".key", "%q is not a valid slug", k.Key)
		} else if seenKind[k.Key] {
			p.add(path+".key", "duplicate %q", k.Key)
		}
		seenKind[k.Key] = true
		validateKind(&p, path, k)
		validateSeriesLink(&p, path, k, m.Kinds)
	}

	sources := map[string]bool{}
	for i, s := range m.Sources {
		path := fmt.Sprintf("sources[%d]", i)
		checkID(&p, path+".id", s.ID, sources)
		if reservedSourceIDs[s.ID] {
			p.add(path+".id", "%q is reserved by the core", s.ID)
		}
		if s.Name == "" {
			p.add(path+".name", "required")
		}
		if s.RequestsPerMinute <= 0 {
			p.add(path+".requests_per_minute", "must be positive")
		}
		for j, pat := range s.URLPatterns {
			if err := checkURLPattern(pat); err != nil {
				p.add(fmt.Sprintf("%s.url_patterns[%d]", path, j), "%v", err)
			}
		}
		sourceKinds := map[string]bool{}
		for j, kind := range s.Kinds {
			kp := fmt.Sprintf("%s.kinds[%d]", path, j)
			if !seenKind[kind] {
				p.add(kp, "unknown kind %q", kind)
			} else if sourceKinds[kind] {
				p.add(kp, "duplicate %q", kind)
			}
			sourceKinds[kind] = true
		}
		switch l := s.KeyLabel; {
		case !utf8.ValidString(l) || strings.IndexFunc(l, isControl) >= 0:
			p.add(path+".key_label", "must be a single line without control characters")
		case utf8.RuneCountInString(l) > maxKeyLabelRunes:
			p.add(path+".key_label", "longer than %d characters", maxKeyLabelRunes)
		}
		switch h := s.KeyHelp; {
		case !utf8.ValidString(h) || strings.IndexFunc(h, isControl) >= 0:
			p.add(path+".key_help", "must be a single line without control characters")
		case utf8.RuneCountInString(h) > maxKeyHelpRunes:
			p.add(path+".key_help", "longer than %d characters", maxKeyHelpRunes)
		case h != "" && s.KeyLabel == "":
			p.add(path+".key_help", "requires key_label")
		}
		validateKeyFields(&p, path+".key_fields", s.KeyLabel, s.KeyFields)
		if s.KeyOptional && s.KeyLabel == "" && len(s.KeyFields) == 0 {
			p.add(path+".key_optional", "key_optional needs a key")
		}
	}
	importers := map[string]bool{}
	for i, im := range m.Importers {
		path := fmt.Sprintf("importers[%d]", i)
		checkID(&p, path+".id", im.ID, importers)
		if im.Name == "" {
			p.add(path+".name", "required")
		}
		switch l := im.ExternalIDLabel; {
		case !utf8.ValidString(l) || strings.IndexFunc(l, isControl) >= 0:
			p.add(path+".external_id_label", "must be a single line without control characters")
		case utf8.RuneCountInString(l) > maxIDLabelRunes:
			p.add(path+".external_id_label", "longer than %d characters", maxIDLabelRunes)
		}
		switch n := im.UnmatchedNote; {
		case !utf8.ValidString(n) || strings.IndexFunc(n, isControl) >= 0:
			p.add(path+".unmatched_note", "must be a single line without control characters")
		case utf8.RuneCountInString(n) > maxUnmatchedNoteRunes:
			p.add(path+".unmatched_note", "longer than %d characters", maxUnmatchedNoteRunes)
		}
		if im.IdlePause && im.AccountLabel == "" {
			p.add(path+".idle_pause", "requires account_label")
		}
		if im.ResolveVia == "" {
			if im.ResolveByTitle {
				p.add(path+".resolve_by_title", "resolve_by_title needs resolve_via")
			}
			if len(im.ResolveViaFallback) > 0 {
				p.add(path+".resolve_via_fallback", "requires resolve_via")
			}
		} else {
			validateResolveViaSource(&p, path+".resolve_via", path+".external_id_type", im.ResolveVia, im.ExternalIDType, im.ResolveByTitle, m.Sources)
			seen := map[string]bool{im.ResolveVia: true}
			for j, id := range im.ResolveViaFallback {
				fp := fmt.Sprintf("%s.resolve_via_fallback[%d]", path, j)
				if seen[id] {
					p.add(fp, "duplicate source %q", id)
					continue
				}
				seen[id] = true
				validateResolveViaSource(&p, fp, fp+".external_id_type", id, im.ExternalIDType, im.ResolveByTitle, m.Sources)
			}
		}
	}
	exporters := map[string]bool{}
	for i, ex := range m.Exporters {
		path := fmt.Sprintf("exporters[%d]", i)
		checkID(&p, path+".id", ex.ID, exporters)
		if ex.Name == "" {
			p.add(path+".name", "required")
		}
		if ex.Extension == "" {
			p.add(path+".extension", "required")
		}
		if ex.MIME == "" {
			p.add(path+".mime", "required")
		}
	}
	return errors.Join(p.list...)
}

// validateKeyFields checks a source's named credential fields: they need a
// group label, at most maxKeyFields, each a unique key slug (starting with a
// letter) with a required, bounded single-line label. An invalid name is
// reported as invalid only: duplicates are checked among valid names, so a
// repeated invalid name gives one "not a valid key" per position.
func validateKeyFields(p *problems, path, groupLabel string, fields []KeyField) {
	if len(fields) == 0 {
		return
	}
	if groupLabel == "" {
		p.add(path, "key_label is the group label and is required with key_fields")
	}
	if len(fields) > maxKeyFields {
		p.add(path, "at most %d fields", maxKeyFields)
	}
	seen := map[string]bool{}
	for i, f := range fields {
		fp := fmt.Sprintf("%s[%d]", path, i)
		switch {
		case !keyRe.MatchString(f.Name):
			p.add(fp+".name", "%q is not a valid key (lower-case letters, digits and _, 1 to 32 characters, starting with a letter)", f.Name)
		case seen[f.Name]:
			p.add(fp+".name", "duplicate %q", f.Name)
		default:
			seen[f.Name] = true
		}
		switch l := f.Label; {
		case !utf8.ValidString(l) || strings.IndexFunc(l, isControl) >= 0:
			p.add(fp+".label", "must be a single line without control characters")
		case l == "":
			p.add(fp+".label", "required")
		case utf8.RuneCountInString(l) > maxKeyFieldLabelRunes:
			p.add(fp+".label", "longer than %d characters", maxKeyFieldLabelRunes)
		}
	}
}

// validateResolveViaSource checks that one resolution source exists, supports
// lookup and can look up the importer's ExternalIDType; otherwise every row
// of every import would fail its lookup. The source error and the external-id
// error have separate paths so a fallback names itself in both. With byTitle
// and an id type the source does not list (or none), the source is only
// searched, so lookup support is not required; a listed id type is also
// looked up, so the lookup check stays.
func validateResolveViaSource(p *problems, path, externalPath, sourceID, idType string, byTitle bool, sources []SourceInfo) {
	var src *SourceInfo
	for i := range sources {
		if sources[i].ID == sourceID {
			src = &sources[i]
			break
		}
	}
	if src == nil {
		p.add(path, "unknown source %q", sourceID)
		return
	}
	if byTitle && (idType == "" || !slices.Contains(src.ExternalIDTypes, idType)) {
		// resolved by a title search only: the id stays on the entry
		return
	}
	if !src.SupportsLookup {
		p.add(path, "source %q does not support lookup", src.ID)
	}
	switch {
	case idType == "":
		p.add(externalPath, "required when resolve_via is set")
	case !slices.Contains(src.ExternalIDTypes, idType):
		p.add(externalPath, "source %q cannot look up %q ids", src.ID, idType)
	}
}

func checkID(p *problems, path, id string, seen map[string]bool) {
	if !idRe.MatchString(id) {
		p.add(path, "%q is not a valid slug", id)
	} else if seen[id] {
		p.add(path, "duplicate %q", id)
	}
	seen[id] = true
}

func validateKind(p *problems, path string, k KindDef) {
	if k.Label == "" {
		p.add(path+".label", "required")
	}
	if k.LabelPlural == "" {
		p.add(path+".label_plural", "required")
	}
	if len(k.TitleLanguages) == 0 {
		p.add(path+".title_languages", "at least one language required")
	}
	seenLang := map[string]bool{}
	for i, l := range k.TitleLanguages {
		if l == AltTitleLang {
			p.add(fmt.Sprintf("%s.title_languages[%d]", path, i), "%q is reserved for alternative titles", l)
		} else if l == "" {
			p.add(fmt.Sprintf("%s.title_languages[%d]", path, i), "empty language")
		} else if seenLang[l] {
			p.add(fmt.Sprintf("%s.title_languages[%d]", path, i), "duplicate %q", l)
		}
		seenLang[l] = true
	}
	seenFallback := map[string]bool{}
	for i, l := range k.TitleFallback {
		at := fmt.Sprintf("%s.title_fallback[%d]", path, i)
		switch {
		case l == AltTitleLang:
			p.add(at, "%q is reserved for alternative titles", l)
		case !slices.Contains(k.TitleLanguages, l) || l == "":
			p.add(at, "%q is not one of the title languages", l)
		case seenFallback[l]:
			p.add(at, "duplicate %q", l)
		}
		seenFallback[l] = true
	}
	for _, t := range []struct {
		name string
		def  TermDef
	}{{"genres", k.Genres}, {"tags", k.Tags}} {
		if t.def.Enabled && t.def.Label == "" {
			p.add(path+"."+t.name+".label", "required when enabled")
		}
	}
	for _, s := range []struct {
		name, label string
	}{{"planned", k.Statuses.Planned}, {"active", k.Statuses.Active}, {"paused", k.Statuses.Paused},
		{"completed", k.Statuses.Completed}, {"dropped", k.Statuses.Dropped}} {
		if s.label == "" {
			p.add(path+".statuses."+s.name, "label required")
		}
	}

	fields := validateFieldList(p, path+".fields", k.Fields, nil)
	validateFieldList(p, path+".series_fields", k.SeriesFields, ReservedSeriesKeys())
	if k.AdultField != "" {
		ap := path + ".adult_field"
		i := slices.IndexFunc(k.Fields, func(f FieldDef) bool { return f.Key == k.AdultField })
		switch {
		case i < 0:
			p.add(ap, "unknown field %q", k.AdultField)
		case k.Fields[i].Type != FieldEnum:
			p.add(ap, "field %q must be an enum field", k.AdultField)
		case !slices.Contains(k.Fields[i].EnumValues, "yes"):
			p.add(ap, "field %q must offer the value \"yes\"", k.AdultField)
		}
	}
	// the series edit form always offers every series field and stores none
	// as required, so a manifest cannot ask otherwise
	for i, f := range k.SeriesFields {
		fp := fmt.Sprintf("%s.series_fields[%d]", path, i)
		if f.Required {
			p.add(fp+".required", "series fields cannot be required")
		}
		if !f.Editable {
			p.add(fp+".editable", "series fields must be editable")
		}
	}
	if h := k.SeriesHint; h != nil {
		hp := path + ".series_hint"
		if h.TitleField == "" && h.PositionField == "" && h.ReleaseField == "" {
			p.add(hp, "name at least one field")
		}
		if h.TitleField != "" {
			if t, ok := fields[h.TitleField]; !ok {
				p.add(hp+".title_field", "no field %q", h.TitleField)
			} else if t != FieldText {
				p.add(hp+".title_field", "field %q is not a text field", h.TitleField)
			}
		}
		if h.PositionField != "" {
			if t, ok := fields[h.PositionField]; !ok {
				p.add(hp+".position_field", "no field %q", h.PositionField)
			} else if t != FieldNumber {
				p.add(hp+".position_field", "field %q is not a number field", h.PositionField)
			}
		}
		if h.ReleaseField != "" {
			if t, ok := fields[h.ReleaseField]; !ok {
				p.add(hp+".release_field", "no field %q", h.ReleaseField)
			} else if t != FieldDate {
				p.add(hp+".release_field", "field %q is not a date field", h.ReleaseField)
			}
		}
	}

	validateProgress(p, path+".progress", k.Progress, fields)
	validateColumns(p, path, k.Columns, fields)
	validateStats(p, path+".stats", k)
	validateRepeat(p, path+".repeat", k.Repeat)
	validateLength(p, path+".length", k.Length, fields)

	for i, s := range k.Sections {
		sp := fmt.Sprintf("%s.sections[%d]", path, i)
		if !validSectionType(s.Type) {
			p.add(sp+".type", "unknown section type %q", s.Type)
		}
		if s.Type == SectionGenres && !k.Genres.Enabled {
			p.add(sp, "genres section requires genres to be enabled")
		}
		if s.Type == SectionTags && !k.Tags.Enabled {
			p.add(sp, "tags section requires tags to be enabled")
		}
		if s.Field != "" {
			if _, ok := fields[s.Field]; !ok {
				p.add(sp+".field", "no field %q", s.Field)
			}
		}
	}
}

// columnHides are the allowed ColumnDef.Hide values.
var columnHides = []string{"", "sm", "md", "lg"}

// validateColumns checks a kind's declared table columns: each names a field
// or a core column (never both, never the always-shown title), once, with a
// bounded single-line label and a known width hint.
func validateColumns(p *problems, path string, cols []ColumnDef, fields map[string]FieldType) {
	seen := map[string]bool{}
	for i, c := range cols {
		cp := fmt.Sprintf("%s.columns[%d]", path, i)
		_, isField := fields[c.Key]
		isCore := slices.Contains(CoreColumns(), c.Key)
		switch {
		case c.Key == "title":
			p.add(cp+".key", "%q is always shown and cannot be declared", c.Key)
		case isField && isCore:
			p.add(cp+".key", "%q names both a field and a core column", c.Key)
		case !isField && !isCore:
			p.add(cp+".key", "%q is neither a field of the kind nor a core column (%s)", c.Key, strings.Join(CoreColumns(), ", "))
		case seen[c.Key]:
			p.add(cp+".key", "duplicate %q", c.Key)
		}
		seen[c.Key] = true
		switch l := c.Label; {
		case !utf8.ValidString(l) || strings.IndexFunc(l, isControl) >= 0:
			p.add(cp+".label", "must be a single line without control characters")
		case l != "" && strings.TrimSpace(l) == "":
			p.add(cp+".label", "must not be blank (leave it empty for the default heading)")
		case utf8.RuneCountInString(strings.TrimSpace(l)) > maxColumnLabelRunes:
			p.add(cp+".label", "longer than %d characters", maxColumnLabelRunes)
		}
		if !slices.Contains(columnHides, c.Hide) {
			p.add(cp+".hide", `%q is not one of "", "sm", "md", "lg"`, c.Hide)
		}
	}
}

func validateProgress(p *problems, path string, ps ProgressSpec, fields map[string]FieldType) {
	types := map[string]ProgressType{}
	for i, d := range ps.Eligible {
		dp := fmt.Sprintf("%s.eligible[%d]", path, i)
		if !keyRe.MatchString(d.Key) {
			p.add(dp+".key", "%q is not a valid key", d.Key)
		} else if _, dup := types[d.Key]; dup {
			p.add(dp+".key", "duplicate %q", d.Key)
		}
		types[d.Key] = d.Type
		if d.Label == "" {
			p.add(dp+".label", "required")
		}
		if !ValidProgressType(d.Type) {
			p.add(dp+".type", "unknown progress type %q (allowed: count, pages, percent, duration)", d.Type)
		}
		if d.TotalField != "" {
			ft, ok := fields[d.TotalField]
			switch {
			case d.Type == Percent:
				p.add(dp+".total_field", "percent progress has no total")
			case !ok:
				p.add(dp+".total_field", "no field %q", d.TotalField)
			case ft != FieldNumber:
				p.add(dp+".total_field", "field %q is not a number field", d.TotalField)
			}
		}
	}
	checkKeys := func(at string, keys []string) bool {
		ok := true
		seen := map[string]bool{}
		for _, key := range keys {
			if _, eligible := types[key]; !eligible {
				p.add(at, "%q is not an eligible progress key", key)
				ok = false
			} else if seen[key] {
				p.add(at, "%q listed twice", key)
				ok = false
			}
			seen[key] = true
		}
		return ok
	}
	if len(ps.Eligible) > 0 {
		if len(ps.Defaults) == 0 {
			p.add(path+".defaults", "at least one default key required")
		}
		if len(ps.Combinations) == 0 {
			p.add(path+".combinations", "at least one combination required")
		}
	}
	defaultsOK := checkKeys(path+".defaults", ps.Defaults)
	matched := false
	for i, c := range ps.Combinations {
		at := fmt.Sprintf("%s.combinations[%d]", path, i)
		if len(c) == 0 {
			p.add(at, "empty combination")
			continue
		}
		checkKeys(at, c)
		if sameSet(c, ps.Defaults) {
			matched = true
		}
	}
	if defaultsOK && len(ps.Defaults) > 0 && len(ps.Combinations) > 0 && !matched {
		p.add(path+".defaults", "not one of the allowed combinations")
	}
	if ps.PrimaryKey != "" {
		t, ok := types[ps.PrimaryKey]
		switch {
		case !ok:
			p.add(path+".primary_key", "%q is not an eligible progress key", ps.PrimaryKey)
		case t != Count && t != Pages:
			p.add(path+".primary_key", "%q must be a count or pages progress, not %s", ps.PrimaryKey, t)
		}
	}
	validateUpgrades(p, path, ps)
	if ps.GroupKey != "" {
		t, ok := types[ps.GroupKey]
		switch {
		case !ok:
			p.add(path+".group_key", "%q is not an eligible progress key", ps.GroupKey)
		case ps.PrimaryKey == "":
			p.add(path+".group_key", "needs a primary_key (it groups the primary track's units)")
		case ps.GroupKey == ps.PrimaryKey:
			p.add(path+".group_key", "must differ from the primary key")
		case t != Count:
			p.add(path+".group_key", "%q must be a count progress, not %s", ps.GroupKey, t)
		}
	}
}

// validateUpgrades checks the progress upgrades of a kind: unique key ids,
// From and To allowed combinations without a key listed twice, To a strict
// superset of From.
func validateUpgrades(p *problems, path string, ps ProgressSpec) {
	allowed := func(keys []string) bool {
		for _, c := range ps.Combinations {
			if sameSet(c, keys) {
				return true
			}
		}
		return false
	}
	ids := map[string]bool{}
	for i, u := range ps.Upgrades {
		up := fmt.Sprintf("%s.upgrades[%d]", path, i)
		if !keyRe.MatchString(u.ID) {
			p.add(up+".id", "%q is not a valid key", u.ID)
		} else if ids[u.ID] {
			p.add(up+".id", "duplicate %q", u.ID)
		}
		ids[u.ID] = true
		fromOK, toOK := len(u.From) > 0, len(u.To) > 0
		for _, side := range []struct {
			name string
			keys []string
			ok   *bool
		}{{"from", u.From, &fromOK}, {"to", u.To, &toOK}} {
			dup := ""
			for i, k := range side.keys {
				if dup == "" && slices.Contains(side.keys[:i], k) {
					dup = k
				}
			}
			switch {
			case len(side.keys) == 0:
				p.add(up+"."+side.name, "required")
			case dup != "":
				p.add(up+"."+side.name, "%q listed twice", dup)
				*side.ok = false
			case !allowed(side.keys):
				p.add(up+"."+side.name, "not one of the allowed combinations")
				*side.ok = false
			}
		}
		if !fromOK || !toOK {
			continue
		}
		for _, k := range u.From {
			if !slices.Contains(u.To, k) {
				p.add(up+".to", "must contain every key of from (%q is missing)", k)
				break
			}
		}
		if sameSet(u.From, u.To) {
			p.add(up+".to", "must add at least one key to from")
		}
	}
}

// validateLength checks a kind's length measures: unique slug keys, labels,
// and one of the three valid shapes over existing number fields.
func validateLength(p *problems, path string, defs []LengthDef, fields map[string]FieldType) {
	seen := map[string]bool{}
	number := func(at, name string) {
		switch t, ok := fields[name]; {
		case !ok:
			p.add(at, "no field %q", name)
		case t != FieldNumber:
			p.add(at, "field %q is not a number field", name)
		}
	}
	for i, d := range defs {
		dp := fmt.Sprintf("%s[%d]", path, i)
		if !keyRe.MatchString(d.Key) {
			p.add(dp+".key", "%q is not a valid key", d.Key)
		} else {
			if seen[d.Key] {
				p.add(dp+".key", "duplicate %q", d.Key)
			}
			seen[d.Key] = true
		}
		if d.Label == "" {
			p.add(dp+".label", "required")
		}
		switch {
		case d.Field != "" && (d.UnitsField != "" || d.PerUnitField != ""):
			p.add(dp, "field cannot be combined with units_field or per_unit_field")
		case d.Field == "" && d.UnitsField == "" && d.PerUnitField == "":
			p.add(dp, "needs field, or units_field (with an optional per_unit_field)")
		case d.UnitsField == "" && d.PerUnitField != "":
			p.add(dp+".per_unit_field", "needs units_field")
		}
		if d.Field != "" {
			number(dp+".field", d.Field)
		}
		if d.UnitsField != "" {
			number(dp+".units_field", d.UnitsField)
		}
		if d.PerUnitField != "" {
			number(dp+".per_unit_field", d.PerUnitField)
		}
	}
}

// validateStats checks a kind's optional statistics declaration against its
// progress tracks and number fields.
func validateStats(p *problems, path string, k KindDef) {
	if k.Stats == nil {
		return
	}
	s := k.Stats
	if s.Time == nil && s.Units == nil {
		p.add(path, "needs a time or a units declaration")
	}
	types := map[string]ProgressType{}
	for _, d := range k.Progress.Eligible {
		types[d.Key] = d.Type
	}
	fields := map[string]FieldType{}
	for _, f := range k.Fields {
		fields[f.Key] = f.Type
	}
	checkProgress := func(at, key, what string, want ...ProgressType) {
		t, ok := types[key]
		switch {
		case !ok:
			p.add(at, "%q is not an eligible progress key", key)
		case !slices.Contains(want, t):
			p.add(at, "%q must be %s, not %s", key, what, t)
		}
	}
	checkNumberField := func(at, name string) {
		ft, ok := fields[name]
		switch {
		case !ok:
			p.add(at, "no field %q", name)
		case ft != FieldNumber:
			p.add(at, "field %q is not a number field", name)
		}
	}
	checkLabel := func(at, label string) {
		switch {
		case label == "":
			p.add(at, "required")
		case !utf8.ValidString(label) || strings.IndexFunc(label, isControl) >= 0:
			p.add(at, "must be a single line without control characters")
		case utf8.RuneCountInString(label) > maxStatsLabelRunes:
			p.add(at, "longer than %d characters", maxStatsLabelRunes)
		}
	}
	if t := s.Time; t != nil {
		tp := path + ".time"
		checkLabel(tp+".label", t.Label)
		if t.DurationKey == "" && t.CompletedField == "" && (t.UnitsKey == "" || t.PerUnitField == "") {
			p.add(tp, "needs duration_key, completed_field, or units_key with per_unit_field")
		}
		if t.DurationKey != "" {
			checkProgress(tp+".duration_key", t.DurationKey, "a duration progress", Duration)
		}
		if t.CompletedField != "" {
			checkNumberField(tp+".completed_field", t.CompletedField)
		}
		switch {
		case t.UnitsKey != "" && t.PerUnitField == "":
			p.add(tp+".per_unit_field", "required with units_key")
		case t.UnitsKey == "" && t.PerUnitField != "":
			p.add(tp+".units_key", "required with per_unit_field")
		}
		if t.UnitsKey != "" {
			checkProgress(tp+".units_key", t.UnitsKey, "a count or pages progress", Count, Pages)
		}
		if t.PerUnitField != "" {
			checkNumberField(tp+".per_unit_field", t.PerUnitField)
		}
	}
	if u := s.Units; u != nil {
		up := path + ".units"
		if u.Key == "" {
			p.add(up+".key", "required")
		} else {
			checkProgress(up+".key", u.Key, "a count or pages progress", Count, Pages)
		}
		checkLabel(up+".label_plural", u.LabelPlural)
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]bool{}
	for _, x := range a {
		m[x] = true
	}
	for _, x := range b {
		if !m[x] {
			return false
		}
	}
	return true
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// validateFieldList checks a list of field declarations at path (for example
// "kinds[0].fields"): keys, labels, types, enum values, units and bounds. Keys
// in reserved are refused. It returns the field types by key.
func validateFieldList(p *problems, path string, list []FieldDef, reserved []string) map[string]FieldType {
	fields := map[string]FieldType{}
	for i, f := range list {
		fp := fmt.Sprintf("%s[%d]", path, i)
		if !keyRe.MatchString(f.Key) {
			p.add(fp+".key", "%q is not a valid key", f.Key)
		} else if _, dup := fields[f.Key]; dup {
			p.add(fp+".key", "duplicate %q", f.Key)
		} else if slices.Contains(reserved, f.Key) {
			p.add(fp+".key", "%q is reserved", f.Key)
		}
		fields[f.Key] = f.Type
		if f.Label == "" {
			p.add(fp+".label", "required")
		}
		if !validFieldType(f.Type) {
			p.add(fp+".type", "unknown field type %q", f.Type)
		}
		if f.SourceRefresh && f.Editable {
			p.add(fp+".source_refresh", "only fields that are not editable may be refreshed from the source")
		}
		if f.Type == FieldEnum && len(f.EnumValues) == 0 {
			p.add(fp+".enum_values", "enum field needs at least one value")
		}
		if f.Type != FieldEnum && len(f.EnumValues) > 0 {
			p.add(fp+".enum_values", "only enum fields take values")
		}
		if f.Unit != "" {
			switch {
			case f.Type != FieldNumber:
				p.add(fp+".unit", "only number fields take a unit")
			case !utf8.ValidString(f.Unit) || strings.IndexFunc(f.Unit, isControl) >= 0:
				p.add(fp+".unit", "must be a single line without control characters")
			case utf8.RuneCountInString(f.Unit) > maxUnitRunes:
				p.add(fp+".unit", "longer than %d characters", maxUnitRunes)
			}
		}
		if f.Min != nil && !finite(*f.Min) {
			p.add(fp+".min", "must be a finite number")
		}
		if f.Max != nil && !finite(*f.Max) {
			p.add(fp+".max", "must be a finite number")
		}
		if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
			p.add(fp, "min %v is above max %v", *f.Min, *f.Max)
		}

	}
	return fields
}

// validateSeriesLink checks the series link of kind k (at path): it names a
// kind of the manifest, each named field exists on that kind with the right
// type, and a series field named like a field of that kind (which takes its
// value) has the same type.
func validateSeriesLink(p *problems, kindPath string, k KindDef, kinds []KindDef) {
	l, path := k.SeriesLink, kindPath+".series_link"
	if l == nil {
		return
	}
	if l.Kind == "" {
		p.add(path+".kind", "required")
		return
	}
	i := slices.IndexFunc(kinds, func(k KindDef) bool { return k.Key == l.Kind })
	if i < 0 {
		p.add(path+".kind", "no kind %q", l.Kind)
		return
	}
	types := map[string]FieldType{}
	for _, f := range kinds[i].Fields {
		types[f.Key] = f.Type
	}
	for j, f := range k.SeriesFields {
		if t, ok := types[f.Key]; ok && t != f.Type {
			p.add(fmt.Sprintf("%s.series_fields[%d].type", kindPath, j), "the linked kind %q has a field %q of type %s", l.Kind, f.Key, t)
		}
	}
	for _, c := range []struct {
		name, field string
		want        FieldType
	}{
		{"description_field", l.DescriptionField, FieldText},
		{"start_field", l.StartField, FieldDate},
		{"end_field", l.EndField, FieldDate},
		{"parts_field", l.PartsField, FieldNumber},
	} {
		if c.field == "" {
			continue
		}
		if t, ok := types[c.field]; !ok {
			p.add(path+"."+c.name, "no field %q on kind %q", c.field, l.Kind)
		} else if t != c.want {
			p.add(path+"."+c.name, "field %q is not a %s field", c.field, c.want)
		}
	}
}

const maxRepeatLabelRunes = 40

// validateRepeat checks a kind's optional repeat labels: both required,
// single line, at most 40 characters.
func validateRepeat(p *problems, path string, r *RepeatDef) {
	if r == nil {
		return
	}
	for _, f := range []struct{ name, v string }{{"action", r.Action}, {"marker", r.Marker}} {
		switch {
		case f.v == "":
			p.add(path+"."+f.name, "required")
		case !utf8.ValidString(f.v) || strings.IndexFunc(f.v, isControl) >= 0:
			p.add(path+"."+f.name, "must be a single line without control characters")
		case utf8.RuneCountInString(f.v) > maxRepeatLabelRunes:
			p.add(path+"."+f.name, "longer than %d characters", maxRepeatLabelRunes)
		}
	}
}
