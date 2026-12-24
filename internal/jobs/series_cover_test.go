package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/allister/allister/internal/library"
)

// seriesWithCover stores a series whose cover is the URL cover.
func (e *syncEnv) seriesWithCover(t *testing.T, cover string) int64 {
	t.Helper()
	ctx := context.Background()
	item := e.save(t, "tvdata", "")
	if err := e.lib.UpsertEntry(ctx, library.Entry{ItemID: item, Status: library.Active}); err != nil {
		t.Fatal(err)
	}
	ser, err := e.lib.CreateSeries(ctx, item, "Saga")
	if err != nil {
		t.Fatal(err)
	}
	e.setSeriesCover(t, ser.ID, cover)
	return ser.ID
}

func (e *syncEnv) setSeriesCover(t *testing.T, id int64, cover string) {
	t.Helper()
	m, _ := e.reg.Manifest("tv")
	k, _ := m.Kind("show")
	if err := e.lib.UpdateSeriesDetails(context.Background(), id, k, library.SeriesDetails{Title: "Saga", CoverPath: cover}); err != nil {
		t.Fatal(err)
	}
}

func (e *syncEnv) seriesCover(t *testing.T, id int64) string {
	t.Helper()
	ser, err := e.lib.SeriesByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ser.CoverPath
}

func (e *syncEnv) coverFiles(t *testing.T) int {
	t.Helper()
	files, err := os.ReadDir(e.deps.CoversDir)
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func TestSeriesCoverDownloadsAStoredURL(t *testing.T) {
	e := newSyncEnv(t)
	id := e.seriesWithCover(t, e.srv.URL+"/ok/s")
	q := testQueue(t, e.d, newClock())
	q.Register(KindSeriesCover, SeriesCover(e.deps))
	kind, p := SeriesCoverJob(1, "tv", id)
	jid := enqueue(t, q, kind, p)
	step(t, q)
	if r := row(t, e.d, jid); r.State != "done" {
		t.Fatalf("job %+v", r)
	}
	if got := e.seriesCover(t, id); !isLocal(got) || e.coverFiles(t) != 1 {
		t.Fatalf("cover %q, %d files", got, e.coverFiles(t))
	}
}

// A URL that gives no image stays, and is asked for once per job.
func TestSeriesCoverFailureKeepsTheURL(t *testing.T) {
	e := newSyncEnv(t)
	url := e.srv.URL + "/missing"
	id := e.seriesWithCover(t, url)
	q := testQueue(t, e.d, newClock())
	q.Register(KindSeriesCover, SeriesCover(e.deps))
	kind, p := SeriesCoverJob(1, "tv", id)
	jid := enqueue(t, q, kind, p)
	step(t, q)
	if r := row(t, e.d, jid); r.State != "failed" {
		t.Fatalf("job %+v", r)
	}
	if got := e.seriesCover(t, id); got != url {
		t.Fatalf("cover %q", got)
	}
}

// A cover changed while the download ran wins; the download is discarded.
func TestSeriesCoverChangedMeanwhile(t *testing.T) {
	e := newSyncEnv(t)
	var id int64
	const other = "https://img.example/other.jpg"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		e.setSeriesCover(t, id, other)
		w.Write([]byte(jpegMagic + "late"))
	}))
	t.Cleanup(srv.Close)
	id = e.seriesWithCover(t, srv.URL+"/x.jpg")
	b, _ := json.Marshal(SeriesCoverPayload{UserID: 1, SeriesID: id, PluginID: "tv"})
	if err := SeriesCover(e.deps)(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if got := e.seriesCover(t, id); got != other || e.coverFiles(t) != 0 {
		t.Fatalf("cover %q, %d files", got, e.coverFiles(t))
	}
}

// A deleted series, or another user's, is nothing to do.
func TestSeriesCoverOfAMissingSeries(t *testing.T) {
	e := newSyncEnv(t)
	url := e.srv.URL + "/ok/s"
	id := e.seriesWithCover(t, url)
	addUser(t, e, 2)
	for _, p := range []SeriesCoverPayload{{UserID: 1, SeriesID: id + 100, PluginID: "tv"}, {UserID: 2, SeriesID: id, PluginID: "tv"}} {
		b, _ := json.Marshal(p)
		if err := SeriesCover(e.deps)(context.Background(), b); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	if got := e.seriesCover(t, id); got != url {
		t.Fatalf("cover %q", got)
	}
}
