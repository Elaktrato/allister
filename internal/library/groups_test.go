package library

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// groupsEnv is an env with the grouped show plugin "tvr" and its groups
// section.
func groupsEnv(t *testing.T) *env {
	t.Helper()
	p := seasonsPlugin()
	k := &p.M.Kinds[0]
	k.Sections = append(k.Sections, plugin.SectionDef{Type: plugin.SectionGroups})
	e := newEnv(t)
	if err := e.reg.Register(p); err != nil {
		t.Fatal(err)
	}
	return e
}

func groupedShow(id string, groups ...plugin.GroupCount) plugin.ItemData {
	d := tvData(id, nil)
	d.Groups = groups
	return d
}

func storedGroups(t *testing.T, l *Library, id int64) []plugin.GroupCount {
	t.Helper()
	it, err := l.Item(bg, id)
	if err != nil || it == nil {
		t.Fatalf("item %d: %v %v", id, it, err)
	}
	return it.Groups
}

func wantGroups(t *testing.T, l *Library, id int64, want ...plugin.GroupCount) {
	t.Helper()
	if got := storedGroups(t, l, id); !slices.Equal(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
}

func TestGroupsStoredByNumberAndReplaced(t *testing.T) {
	l := groupsEnv(t).lib
	id, err := l.SaveItem(bg, "tvr", "show", groupedShow("g1", plugin.GroupCount{Number: 2, Units: 8}, plugin.GroupCount{Number: 1, Units: 10}))
	if err != nil {
		t.Fatal(err)
	}
	wantGroups(t, l, id, plugin.GroupCount{Number: 1, Units: 10}, plugin.GroupCount{Number: 2, Units: 8})
	now := time.Now()
	if err := l.SaveGroups(bg, id, []plugin.GroupCount{{Number: 1, Units: 10}, {Number: 2, Units: 9}}, now); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, l, id, plugin.GroupCount{Number: 1, Units: 10}, plugin.GroupCount{Number: 2, Units: 9})
	// an empty answer keeps what is stored
	if err := l.SaveGroups(bg, id, nil, now); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, l, id, plugin.GroupCount{Number: 1, Units: 10}, plugin.GroupCount{Number: 2, Units: 9})
	for _, bad := range [][]plugin.GroupCount{{{Number: 0, Units: 1}}, {{Number: 1, Units: 0}}, {{Number: 1, Units: 1}, {Number: 1, Units: 2}}} {
		if err := l.SaveGroups(bg, id, bad, now); !errors.Is(err, ErrInvalid) {
			t.Errorf("SaveGroups(%v) = %v, want ErrInvalid", bad, err)
		}
	}
	if err := l.SaveGroups(bg, 999, nil, now); !errors.Is(err, ErrNoEntry) {
		t.Errorf("unknown item: %v, want ErrNoEntry", err)
	}
}

func TestGroupsOfAKindWithoutGroupTrackAreDropped(t *testing.T) {
	l := newLib(t)
	id, err := l.SaveItem(bg, "tv", "show", groupedShow("g1", plugin.GroupCount{Number: 1, Units: 10}))
	if err != nil {
		t.Fatal(err)
	}
	wantGroups(t, l, id)
}

func TestGroupsInComparisonAndFill(t *testing.T) {
	l := groupsEnv(t).lib
	id, err := l.SaveItem(bg, "tvr", "show", groupedShow("g1", plugin.GroupCount{Number: 1, Units: 10}))
	if err != nil {
		t.Fatal(err)
	}
	in := groupedShow("g1", plugin.GroupCount{Number: 1, Units: 10}, plugin.GroupCount{Number: 2, Units: 3})
	cs, err := l.ItemChanges(bg, id, in, nil, false)
	if err != nil || len(cs) != 1 || cs[0].Key != "groups" || cs[0].Label != "Episodes per season" || !slices.Equal(cs[0].Added, []string{"Season 2: 3"}) {
		t.Fatalf("changes = %+v, %v", cs, err)
	}
	// the source keeps the counts current: a fill replaces them
	if applied, err := l.FillFromSource(bg, id, in, nil, false); err != nil || !slices.Equal(applied, []string{"groups"}) {
		t.Fatalf("fill = %v, %v", applied, err)
	}
	wantGroups(t, l, id, in.Groups...)
	if applied, err := l.FillFromSource(bg, id, groupedShow("g1"), nil, false); err != nil || len(applied) != 0 {
		t.Fatalf("fill without groups = %v, %v", applied, err)
	}
	wantGroups(t, l, id, in.Groups...)
}

func TestConvertToSourceTakesGroups(t *testing.T) {
	l := groupsEnv(t).lib
	d := tvData("m1", nil)
	d.Source = "manual"
	id, err := l.SaveItem(bg, "tvr", "show", d)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.ConvertToSource(bg, id, groupedShow("g1", plugin.GroupCount{Number: 1, Units: 6})); err != nil {
		t.Fatal(err)
	}
	wantGroups(t, l, id, plugin.GroupCount{Number: 1, Units: 6})
}

func TestGroupsInBackup(t *testing.T) {
	src, dst := groupsEnv(t).lib, groupsEnv(t).lib
	want := []plugin.GroupCount{{Number: 1, Units: 10}, {Number: 2, Units: 8}}
	if _, err := src.SaveItem(bg, "tvr", "show", groupedShow("g1", want...)); err != nil {
		t.Fatal(err)
	}
	var items []BackupItem
	if err := src.BackupItems(bg, 0, func(bi BackupItem) error { items = append(items, bi); return nil }); err != nil || len(items) != 1 {
		t.Fatalf("backup: %d items, %v", len(items), err)
	}
	if _, err := dst.RestoreItem(bg, items[0], RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	it, err := dst.ItemBySource(bg, "tvr", "show", "tvdata", "g1")
	if err != nil || it == nil || !slices.Equal(it.Groups, want) {
		t.Fatalf("restored = %+v, %v", it, err)
	}
}

func TestMissingGroups(t *testing.T) {
	e := groupsEnv(t)
	l := e.lib
	save := func(plug string, d plugin.ItemData) int64 {
		id, err := l.SaveItem(bg, plug, "show", d)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	save("tvr", groupedShow("fresh", plugin.GroupCount{Number: 1, Units: 1}))
	never := save("tvr", groupedShow("never"))
	save("tv", groupedShow("other")) // its kind shows no groups
	m := groupedShow("manual")
	m.Source = "manual"
	save("tvr", m)
	ids := func() []int64 {
		got, err := l.MissingGroups(bg, "sync_groups")
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, s := range got {
			out = append(out, s.ItemID)
		}
		return out
	}
	if got := ids(); !slices.Equal(got, []int64{never}) {
		t.Fatalf("missing = %v, want only the item never asked (%d)", got, never)
	}
	// an item whose source has no answer counts as asked
	if err := l.SaveGroups(bg, never, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := ids(); len(got) != 0 {
		t.Fatalf("missing after an empty answer = %v", got)
	}
}
