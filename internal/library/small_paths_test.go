package library

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

func TestUserExists(t *testing.T) {
	e := newEnv(t)
	st := New(e.db, e.reg)
	ctx := context.Background()
	if ok, err := st.UserExists(ctx, 1); !ok || err != nil {
		t.Errorf("user 1: %v %v", ok, err)
	}
	if ok, err := st.UserExists(ctx, 999); ok || err != nil {
		t.Errorf("user 999: %v %v", ok, err)
	}
	e.db.Close()
	if _, err := st.UserExists(ctx, 1); err == nil || !strings.Contains(err.Error(), "user exists") {
		t.Errorf("closed database: %v", err)
	}
}

// TestErrorTexts: the typed errors read like the sentinels they match.
func TestErrorTexts(t *testing.T) {
	saved := &AlreadySavedError{ExistingID: 42}
	if !errors.Is(saved, ErrAlreadySaved) || saved.Error() != ErrAlreadySaved.Error()+" (id 42)" {
		t.Errorf("AlreadySavedError = %q", saved.Error())
	}
	if !errors.Is(errUnknownItem, ErrInvalid) || !errors.Is(errUnknownItem, ErrNoEntry) || errUnknownItem.Error() != ErrInvalid.Error()+": unknown item" {
		t.Errorf("errUnknownItem = %q", errUnknownItem.Error())
	}
	fe := &FilterError{Key: "pages", Reason: "not a number"}
	if !errors.Is(fe, ErrInvalid) || fe.Error() != ErrInvalid.Error()+`: filter "pages": not a number` {
		t.Errorf("FilterError = %q", fe.Error())
	}
}

func TestFieldValueSet(t *testing.T) {
	n, d := 1.0, day(2024, 1, 2)
	for _, tc := range []struct {
		typ  plugin.FieldType
		v    plugin.FieldValue
		want bool
	}{
		{plugin.FieldNumber, plugin.FieldValue{Num: &n}, true},
		{plugin.FieldNumber, plugin.FieldValue{Text: "1"}, false},
		{plugin.FieldDate, plugin.FieldValue{Date: &d}, true},
		{plugin.FieldDate, plugin.FieldValue{}, false},
		{plugin.FieldList, plugin.FieldValue{List: []string{"a"}}, true},
		{plugin.FieldList, plugin.FieldValue{List: []string{}}, false},
		{plugin.FieldText, plugin.FieldValue{Text: " x "}, true},
		{plugin.FieldText, plugin.FieldValue{Text: "  "}, false},
		{plugin.FieldEnum, plugin.FieldValue{Text: "a"}, true},
		{plugin.FieldURL, plugin.FieldValue{}, false},
	} {
		if got := fieldValueSet(tc.typ, tc.v); got != tc.want {
			t.Errorf("fieldValueSet(%s, %+v) = %v, want %v", tc.typ, tc.v, got, tc.want)
		}
	}
}

func TestRestoreSeriesCover(t *testing.T) {
	ctx := context.Background()
	resolver := func(stored, note string, err error) RestoreOptions {
		return RestoreOptions{ResolveCover: func(context.Context, string) (string, string, error) { return stored, note, err }}
	}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name       string
		opts       RestoreOptions
		file       string
		wantStored string
		wantNote   string
		wantErr    error
	}{
		{"stored", resolver("abc.jpg", "", nil), "a.jpg", "abc.jpg", "", nil},
		{"not a file name", resolver("abc.jpg", "", nil), "../a.jpg", "", "not a plain file name", nil},
		{"no resolver", RestoreOptions{}, "a.jpg", "", "not part of the backup", nil},
		{"resolver error", resolver("", "", boom), "a.jpg", "", "", boom},
		{"refused without note", resolver("", "", nil), "a.jpg", "", "the cover is not restored", nil},
		{"refused with note", resolver("", "not an image", nil), "a.jpg", "", "not an image: restored without a cover", nil},
		{"stored name unusable", resolver("a/b.jpg", "", nil), "a.jpg", "", "the cover is not restored", nil},
	} {
		stored, note, err := restoreSeriesCover(ctx, tc.opts, tc.file)
		if stored != tc.wantStored || !strings.Contains(note, tc.wantNote) || (tc.wantNote == "" && note != "") || !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: %q %q %v, want %q %q %v", tc.name, stored, note, err, tc.wantStored, tc.wantNote, tc.wantErr)
		}
	}
}

func TestRestoreParentUID(t *testing.T) {
	if uid, note := restoreParentUID(""); uid != "" || note != "" {
		t.Errorf("empty: %q %q", uid, note)
	}
	if uid, note := restoreParentUID("s-1"); uid != "s-1" || note != "" {
		t.Errorf("valid: %q %q", uid, note)
	}
	for _, bad := range []string{strings.Repeat("u", 101), "a\nb"} {
		if uid, note := restoreParentUID(bad); uid != "" || note == "" {
			t.Errorf("%.10q: %q %q", bad, uid, note)
		}
	}
}
