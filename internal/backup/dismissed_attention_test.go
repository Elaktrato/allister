package backup

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/allister/allister/internal/library"
)

const attentionRowsQuery = `SELECT i.source_id || ':' || d.problem || '@' || d.dismissed_at FROM dismissed_attention d
	JOIN items i ON i.id = d.item_id ORDER BY i.source_id, d.problem`

func TestBackupRoundTripKeepsDismissedAttention(t *testing.T) {
	a := newEnv(t)
	i1 := a.book("1", "", &library.Entry{Status: library.Planned})
	i2 := a.book("2", "", &library.Entry{Status: library.Planned})
	for _, d := range []struct {
		id  int64
		typ string
	}{{i1, "rating"}, {i1, "cover"}, {i2, "year"}} {
		if err := a.lib.DismissAttention(bg, d.id, d.typ); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`UPDATE dismissed_attention SET dismissed_at = '2026-03-04T05:06:07Z'`); err != nil {
		t.Fatal(err)
	}
	data := a.archive()
	_, files := open(t, data)
	body := string(files["backup.json"])
	if !strings.Contains(body, `"format_version":9`) || strings.Index(body, `"dismissed_attention":[`) < strings.Index(body, `"goals":[`) {
		t.Fatalf("dismissed_attention missing or out of order: %s", body)
	}

	b := newEnv(t)
	rep := mustRestore(t, b, data)
	if rep.DismissedAttention != 3 || rep.DismissedAttentionSkipped != 0 || rep.DismissedAttentionLeftOut != 0 {
		t.Fatalf("report = %+v", rep)
	}
	want := "1:cover@2026-03-04T05:06:07Z;1:rating@2026-03-04T05:06:07Z;2:year@2026-03-04T05:06:07Z"
	if got := strings.Join(b.tableRows(attentionRowsQuery), ";"); got != want {
		t.Fatalf("dismissals = %s", got)
	}
	// restoring again adds nothing
	rep = mustRestore(t, b, data)
	if rep.DismissedAttention != 0 || rep.DismissedAttentionSkipped != 3 {
		t.Fatalf("second report = %+v", rep)
	}
	if got := b.tableRows(attentionRowsQuery); len(got) != 3 {
		t.Fatalf("dismissals after second restore = %v", got)
	}
}

func TestRestoreDismissedAttentionMerge(t *testing.T) {
	b := newEnv(t)
	i1 := b.book("1", "", &library.Entry{Status: library.Planned})
	b.book("2", "", &library.Entry{Status: library.Planned})
	if err := b.lib.DismissAttention(bg, i1, "rating"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.db.Exec(`UPDATE dismissed_attention SET dismissed_at = '2020-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	row := func(id, problem, at string) string {
		return `{"item":` + ref(id) + `,"problem":"` + problem + `","dismissed_at":"` + at + `"}`
	}
	body := header("7") + `],"dismissed_attention":[` + strings.Join([]string{
		row("1", "rating", "2026-01-02T03:04:05Z"),  // present: skipped, the stored stamp stays
		row("1", "cover", "2026-01-02T03:04:05Z"),   // added
		row("2", "length", "2026-01-02T03:04:05Z"),  // added
		row("gone", "year", "2026-01-02T03:04:05Z"), // left out
		row("2", "colour", "2026-01-02T03:04:05Z"),  // not valid
		row("2", "year", "yesterday"),               // not valid
	}, ",") + `]}`
	rep := mustRestore(t, b, zipOf(t, entry{name: "backup.json", body: []byte(body)}))
	if rep.DismissedAttention != 2 || rep.DismissedAttentionSkipped != 1 || rep.DismissedAttentionLeftOut != 1 || len(rep.Notes) != 2 {
		t.Fatalf("report = %+v", rep)
	}
	want := "1:cover@2026-01-02T03:04:05Z;1:rating@2020-01-01T00:00:00Z;2:length@2026-01-02T03:04:05Z"
	if got := strings.Join(b.tableRows(attentionRowsQuery), ";"); got != want {
		t.Fatalf("dismissals = %s", got)
	}
}

func TestRestoreRefusesDismissedAttentionBeforeItems(t *testing.T) {
	e := newEnv(t)
	body := `{"format":"allister.backup","format_version":8,"dismissed_attention":[],"items":[]}`
	if _, err := e.restore(zipOf(t, entry{name: "backup.json", body: []byte(body)}), Limits{}, nil); err == nil ||
		!strings.Contains(err.Error(), `"dismissed_attention" must come after "items"`) {
		t.Fatalf("err = %v", err)
	}
	e = newEnv(t)
	body = header("7") + `],"dismissed_attention":[],"dismissed_attention":[]}`
	rep, err := e.restore(zipOf(t, entry{name: "backup.json", body: []byte(body)}), Limits{}, nil)
	if err != nil || !strings.Contains(rep.Aborted, `more than one "dismissed_attention"`) {
		t.Fatalf("report = %+v, %v", rep, err)
	}
}

func TestEveryOlderFormatRestoresAndNewerIsRefused(t *testing.T) {
	for v := 1; v <= 9; v++ {
		e := newEnv(t)
		data := zipOf(t, entry{name: "backup.json", body: []byte(header(strconv.Itoa(v)) + `]}`)})
		if _, err := e.restore(data, Limits{}, nil); err != nil {
			t.Errorf("format %d refused: %v", v, err)
		}
	}
	e := newEnv(t)
	_, err := e.restore(zipOf(t, entry{name: "backup.json", body: []byte(header("10") + `]}`)}), Limits{}, nil)
	if err == nil || !strings.Contains(err.Error(), "format version 10") {
		t.Fatalf("format 10: %v", err)
	}
}

func TestReplaceRestoreReplacesDismissedAttention(t *testing.T) {
	src := newEnv(t)
	s1 := src.book("1", "", &library.Entry{Status: library.Planned})
	if err := src.lib.DismissAttention(bg, s1, "year"); err != nil {
		t.Fatal(err)
	}
	data := src.archive()

	dst := newEnv(t)
	d1 := dst.book("9", "", &library.Entry{Status: library.Planned})
	if err := dst.lib.DismissAttention(bg, d1, "rating"); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bg, bytes.NewReader(data), int64(len(data)), Options{Library: dst.lib, CoversDir: dst.covers, Replace: true}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(dst.tableRows(`SELECT i.source_id || ':' || d.problem FROM dismissed_attention d JOIN items i ON i.id = d.item_id`), ";"); got != "1:year" {
		t.Fatalf("dismissals after replace = %s", got)
	}
}

// TestRestoreDismissedAttentionResolvesAliasIdentity: a dismissal whose item
// is named by an identity that is an alias of a library item lands on that item.
func TestRestoreDismissedAttentionResolvesAliasIdentity(t *testing.T) {
	b := newEnv(t)
	b.book("1", "", &library.Entry{Status: library.Planned})
	body := header("7") + `],"aliases":[` +
		`{"item":` + ref("1") + `,"alias":` + ref("9") + `}],"dismissed_attention":[` +
		`{"item":` + ref("9") + `,"problem":"cover","dismissed_at":"2026-01-02T03:04:05Z"}]}` // 9 is an alias of 1
	rep := mustRestore(t, b, zipOf(t, entry{name: "backup.json", body: []byte(body)}))
	if rep.DismissedAttention != 1 || rep.DismissedAttentionLeftOut != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if got := strings.Join(b.tableRows(attentionRowsQuery), ";"); got != "1:cover@2026-01-02T03:04:05Z" {
		t.Fatalf("dismissals = %s", got)
	}
}
