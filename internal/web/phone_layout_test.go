package web

import (
	"strings"
	"testing"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugins/anilist"
)

// TestCardAndRowButtonsShareOneSize: the +1 and the edit button of a list row
// and of a card are the same square at every width; on a touch screen
// input.css extends its tap area to 40 x 44 px.
func TestCardAndRowButtonsShareOneSize(t *testing.T) {
	e := newEnv(t)
	e.addEntry(t, anilist.AniList, "1", ip(12), library.Active, 3)
	for _, view := range []string{"table", "cards"} {
		b := e.get("/anime?view=" + view).Body.String()
		for end, tag := range map[string]string{`>+1</button>`: "<button", `aria-hidden="true">edit</span></a>`: "<a "} {
			i := strings.Index(b, end)
			if i < 0 {
				t.Fatalf("%s: no %s", view, end)
			}
			mustContain(t, b[strings.LastIndex(b[:i], tag):i], `class="btn-icon `)
		}
	}
}

// TestPhoneLayoutHidesSecondaryColumns: the table keeps the cover, title,
// progress and status below sm; the other columns (head and cells) show from
// sm up.
func TestPhoneLayoutHidesSecondaryColumns(t *testing.T) {
	e := newEnv(t)
	e.addEntry(t, anilist.AniList, "1", ip(12), library.Active, 3)
	b := e.get("/anime?view=table").Body.String()
	row := b[strings.Index(b, "<tr data-row"):]
	row = row[:strings.Index(row, "</tr>")]
	mustContain(t, row, `<td class="hidden py-2 pr-3 sm:table-cell" data-score`)
	mustNotContain(t, row, `<td class="py-2 pr-3" data-score`)
	head := b[strings.Index(b, "<thead"):strings.Index(b, "</thead>")]
	mustContain(t, head, `class="hidden py-2 pr-3 font-medium sm:table-cell"`)
}

// TestBaseLayoutSafeArea: the standalone window keeps clear of the notch and
// the home indicator.
func TestBaseLayoutSafeArea(t *testing.T) {
	e := newEnv(t)
	b := e.get("/anime").Body.String()
	mustContain(t, b, "viewport-fit=cover", "pb-[env(safe-area-inset-bottom)]", "pl-[env(safe-area-inset-left)]", "pr-[env(safe-area-inset-right)]")
}

// TestFloatingBulkBarKeepsClearOfTheHomeIndicator: the classes app.js applies
// while the bar floats at the bottom carry the bottom safe-area padding (the
// template holds the string, so Tailwind generates the class).
func TestFloatingBulkBarKeepsClearOfTheHomeIndicator(t *testing.T) {
	fe := newFixtureEnv(t)
	fe.bulkBooks(t, []string{"Alpha"}, []library.Status{library.Planned})
	body := fe.get("/book").Body.String()
	mustContain(t, body, `data-float-class="fixed inset-x-0 bottom-0 z-50 pb-[max(0.75rem,env(safe-area-inset-bottom))]"`)
}
