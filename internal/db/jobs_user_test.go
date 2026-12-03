package db

import (
	"database/sql"
	"encoding/json"
	"maps"
	"testing"

	"github.com/pressly/goose/v3"
)

// jobRow is one jobs row with every column that must survive 00031.
type jobRow struct {
	kind, payload, state, runAfter, lastError string
	attempts, partials                        int
	finishedAt                                sql.NullString
}

func jobRows(t *testing.T, d *sql.DB) map[int64]jobRow {
	t.Helper()
	rows, err := d.Query(`SELECT id, kind, payload_json, state, run_after, last_error, attempts, partials, finished_at FROM jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]jobRow{}
	for rows.Next() {
		var id int64
		var r jobRow
		if err := rows.Scan(&id, &r.kind, &r.payload, &r.state, &r.runAfter, &r.lastError, &r.attempts, &r.partials, &r.finishedAt); err != nil {
			t.Fatal(err)
		}
		out[id] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMigrationAddsUserToQueuedJobs: 00031 gives every queued (pending,
// running or failed) job whose payload is a JSON object "user_id": 1 and
// changes nothing else; finished jobs, malformed payloads, payloads that are
// valid JSON but not an object, and payloads that already name a user stay
// byte for byte as they are. Down takes the user away again.
func TestMigrationAddsUserToQueuedJobs(t *testing.T) {
	p, _ := seededAt28(t)
	d30 := openAt(t, p, 30)
	// valid JSON that is not an object, and an object that already has a
	// user (neither may change), plus a spaced object (it gains the user)
	for _, pl := range []string{`[1,2]`, `"text"`, `42`, `null`, `{"item_id":9,"user_id":2}`, `{"item_id":9,"user_id":null}`, `{ "item_id" : 4 , "plugin_id" : "book" }`, `{}`} {
		mustExec(t, d30, `INSERT INTO jobs(kind, payload_json, state, run_after) VALUES('sync_item', ?, 'pending', '2026-01-01T00:00:00Z')`, pl)
	}
	before := jobRows(t, d30)
	d30.Close()
	if n := len(before); n < 30 {
		t.Fatalf("seed holds %d jobs", n)
	}
	var malformed int64
	for id, r := range before {
		if r.payload == "not json" {
			malformed = id
		}
	}
	if malformed == 0 {
		t.Fatal("the seed holds no malformed payload")
	}

	d := openAt(t, p, 31)
	if v, err := goose.GetDBVersion(d); err != nil || v != 31 {
		t.Fatalf("version = %d, %v", v, err)
	}
	after := jobRows(t, d)
	if len(after) != len(before) {
		t.Fatalf("jobs = %d, want %d", len(after), len(before))
	}
	gained := 0
	for id, b := range before {
		a := after[id]
		// every column but the payload is untouched
		bb, aa := b, a
		bb.payload, aa.payload = "", ""
		if bb != aa {
			t.Errorf("job %d: %+v, want %+v", id, aa, bb)
		}
		var obj map[string]any
		isObject := json.Unmarshal([]byte(b.payload), &obj) == nil && obj != nil
		_, hasUser := obj["user_id"]
		queued := b.state == "pending" || b.state == "running" || b.state == "failed"
		if !queued || !isObject || hasUser {
			if a.payload != b.payload {
				t.Errorf("job %d (%s, %s): payload %q, want it unchanged %q", id, b.kind, b.state, a.payload, b.payload)
			}
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(a.payload), &got); err != nil {
			t.Errorf("job %d: payload %q: %v", id, a.payload, err)
			continue
		}
		if got["user_id"] != float64(1) {
			t.Errorf("job %d (%s, %s): user_id = %v in %q, want 1", id, b.kind, b.state, got["user_id"], a.payload)
		}
		delete(got, "user_id")
		if !maps.Equal(got, obj) {
			t.Errorf("job %d: payload %q, want %q plus user_id", id, a.payload, b.payload)
		}
		gained++
	}
	// 6 kinds x 3 queued states, the spaced object and {}
	if gained != 6*3+2 {
		t.Errorf("%d jobs gained the user, want %d", gained, 6*3+2)
	}
	if after[malformed].payload != "not json" {
		t.Errorf("malformed payload = %q", after[malformed].payload)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM jobs WHERE kind = 'sync_item' AND state = 'pending' AND payload_json GLOB '*"user_id":1*'`); n < 2 {
		t.Errorf("queued sync_item jobs with user 1 = %d", n)
	}

	if err := goose.DownTo(d, "migrations", 30); err != nil {
		t.Fatal(err)
	}
	down := jobRows(t, d)
	d.Close()
	for id, b := range before {
		if b.payload == `{"item_id":9,"user_id":2}` || b.payload == `{ "item_id" : 4 , "plugin_id" : "book" }` {
			continue // down removes any user; the spaced one comes back compact
		}
		if down[id] != b {
			t.Errorf("down: job %d = %+v, want %+v", id, down[id], b)
		}
	}
}
