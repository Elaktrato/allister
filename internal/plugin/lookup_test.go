package plugin

import "testing"

func TestLookups(t *testing.T) {
	k := KindDef{Key: "book", Fields: []FieldDef{{Key: "year", Label: "Year"}},
		Progress: ProgressSpec{Eligible: []ProgressDef{{Key: "pages", Type: Count}}}}
	m := Manifest{Kinds: []KindDef{{Key: "series"}, k}}

	if got, ok := m.Kind("book"); !ok || got.Key != "book" || len(got.Fields) != 1 {
		t.Errorf("Kind(book) = %+v, %v", got, ok)
	}
	if _, ok := m.Kind("other"); ok {
		t.Error("Kind(other) found")
	}
	if got, ok := k.Field("year"); !ok || got.Label != "Year" {
		t.Errorf("Field(year) = %+v, %v", got, ok)
	}
	for _, key := range []string{"", "pages"} {
		if _, ok := k.Field(key); ok {
			t.Errorf("Field(%q) found", key)
		}
	}
	if got, ok := k.Progress.Track("pages"); !ok || got.Type != Count {
		t.Errorf("Track(pages) = %+v, %v", got, ok)
	}
	if _, ok := k.Progress.Track("year"); ok {
		t.Error("Track(year) found")
	}
}
