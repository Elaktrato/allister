package db

import (
	"database/sql"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// settingsRows returns every settings row, key -> value.
func settingsRows(t *testing.T, d *sql.DB) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT key, value FROM settings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// settingsFamilies are the key families the seeded database must hold, so
// the rename is proved on each of them.
var settingsFamilies = []string{
	"plugin.", "source.", "backup.config", "backup.state", "backup.secret.",
	"notify.config", "notify.secret.", "notify.release_watermark", "notify.sequel.",
	"covers.sweep", "appearance.", "time_zone", "list_paging",
	"access.calendar_token", "access.mode",
}

func TestSettingsKeysMoveToUserOne(t *testing.T) {
	p, _ := seededAt28(t)
	d29 := openAt(t, p, 29)
	before := settingsRows(t, d29)
	d29.Close()
	for _, fam := range settingsFamilies {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(before)), func(k string) bool { return strings.HasPrefix(k, fam) }) {
			t.Fatalf("the seed holds no key of family %q", fam)
		}
	}

	d := openAt(t, p, 30)
	defer d.Close()
	if v, err := goose.GetDBVersion(d); err != nil || v != 30 {
		t.Fatalf("version = %d, %v", v, err)
	}
	after := settingsRows(t, d)
	if len(after) != len(before) {
		t.Errorf("settings rows = %d, want %d", len(after), len(before))
	}
	for k, v := range before {
		if k == "access.mode" {
			if got, ok := after[k]; !ok || got != v {
				t.Errorf("access.mode = %q (%v), want %q", got, ok, v)
			}
			if _, ok := after["u.1."+k]; ok {
				t.Error("access.mode was copied to u.1.")
			}
			continue
		}
		if got, ok := after["u.1."+k]; !ok || got != v {
			t.Errorf("u.1.%s = %q (%v), want %q", k, got, ok, v)
		}
		if _, ok := after[k]; ok {
			t.Errorf("%s is still readable under its old name", k)
		}
	}
	for k := range after {
		if k != "access.mode" && !strings.HasPrefix(k, "u.1.") {
			t.Errorf("global key %q left after the rename", k)
		}
		if strings.HasPrefix(k, "u.1.u.1.") {
			t.Errorf("key %q renamed twice", k)
		}
	}

	// down restores the old names byte for byte
	if err := goose.DownTo(d, "migrations", 29); err != nil {
		t.Fatal(err)
	}
	if got := settingsRows(t, d); !maps.Equal(got, before) {
		t.Errorf("down: settings differ from v29:\n got %v\nwant %v", got, before)
	}
}
