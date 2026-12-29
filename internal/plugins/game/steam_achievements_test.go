package game

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/plugin"
)

func steamAchievements(t *testing.T, rec *steamTestRecorder, status int, body string) ([]plugin.Achievement, error) {
	t.Helper()
	c, _ := newSteamTestClient(t, rec, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}, nil, "secret-key")
	return steamAccountImporter{c: c}.Achievements(context.Background(), " 76561198000000000 ",
		plugin.ParsedEntry{ExternalIDs: map[string]string{"steam": "440"}})
}

func TestSteamAchievements(t *testing.T) {
	rec := &steamTestRecorder{}
	got, err := steamAchievements(t, rec, 200, `{"playerstats":{"steamID":"76561198000000000","gameName":"TF2","success":true,"achievements":[
		{"apiname":"WIN","achieved":1,"unlocktime":1767225600,"name":"Winner","description":"Win\na round"},
		{"apiname":"OLD","achieved":1,"unlocktime":0,"name":"","description":""},
		{"apiname":"OPEN","achieved":0,"unlocktime":0,"name":"Open","description":"Hidden"},
		{"apiname":"WIN","achieved":0,"unlocktime":0,"name":"Again"}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("achievements = %+v", got)
	}
	if a := got[0]; a.Key != "WIN" || a.Name != "Winner" || a.Description != "Win a round" || !a.Unlocked || !a.UnlockedAt.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("first = %+v", a)
	}
	if a := got[1]; a.Name != "OLD" || !a.Unlocked || a.UnlockedAt != nil {
		t.Errorf("unlock without a time = %+v", a)
	}
	if a := got[2]; a.Unlocked || a.UnlockedAt != nil {
		t.Errorf("locked = %+v", a)
	}
	r := rec.only(t, "api")
	if r.path != "/ISteamUserStats/GetPlayerAchievements/v1/" || r.query.Get("appid") != "440" || r.query.Get("steamid") != "76561198000000000" || r.query.Get("l") != "english" {
		t.Errorf("request = %+v", r)
	}
}

func TestSteamAchievementsAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
		text   string
	}{
		{"no stats", 400, `{"playerstats":{"error":"Requested app has no stats","success":false}}`, nil, ""},
		{"no achievements", 200, `{"playerstats":{"success":true}}`, nil, ""},
		{"private", 403, `{"playerstats":{"error":"Profile is not public","success":false}}`, plugin.ErrBadInput, "ame details"},
		{"rate limited", 429, `slow down`, plugin.ErrRateLimited, ""},
		{"down", 503, `oops`, plugin.ErrUnavailable, ""},
		{"not json", 200, `<html>`, plugin.ErrBadResponse, ""},
		{"unknown refusal", 200, `{"playerstats":{"success":false}}`, plugin.ErrBadResponse, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := steamAchievements(t, &steamTestRecorder{}, tc.status, tc.body)
			if !errors.Is(err, tc.want) || len(got) != 0 {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
			if err != nil && (strings.Contains(err.Error(), "secret-key") || !strings.Contains(err.Error(), tc.text)) {
				t.Fatalf("message = %q", err)
			}
		})
	}
}
