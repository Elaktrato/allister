package game

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/allister/allister/internal/plugin"
)

const (
	maxAchievementKeyRunes  = 200
	maxAchievementNameRunes = 300
	maxAchievementDescRunes = 1000
	// maxAchievements is far above any real game; more is broken data.
	maxAchievements = 20000

	steamPrivateHint = `Steam does not share them; set "Game details" to public in your Steam privacy settings`
)

// steamPlayerStats is a GetPlayerAchievements answer. A refusal has the same
// shape with Success false and the reason in Error, under status 400 or 403.
type steamPlayerStats struct {
	PlayerStats struct {
		Success      bool   `json:"success"`
		Error        string `json:"error"`
		Achievements []struct {
			APIName     string `json:"apiname"`
			Achieved    int    `json:"achieved"`
			UnlockTime  int64  `json:"unlocktime"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"achievements"`
	} `json:"playerstats"`
}

// Achievements fetches the account's achievements of the row's game.
func (si steamAccountImporter) Achievements(ctx context.Context, steamID string, e plugin.ParsedEntry) ([]plugin.Achievement, error) {
	return si.c.playerAchievements(ctx, steamID, e.ExternalIDs[SourceSteam])
}

// playerAchievements fetches every achievement of one game with the
// account's unlock state, named in English. A game without achievements
// yields none. A private account is plugin.ErrBadInput with the way to fix
// it; other errors are ownedGames'.
func (c *steamClient) playerAchievements(ctx context.Context, steamID, appID string) ([]plugin.Achievement, error) {
	id, err := steamAppID(appID)
	if err != nil {
		return nil, err
	}
	key, err := c.requireKey(ctx)
	if err != nil {
		return nil, err
	}
	req, err := c.request(ctx, c.apiBase, "/ISteamUserStats/GetPlayerAchievements/v1/", url.Values{
		"key":     {key},
		"steamid": {strings.TrimSpace(steamID)},
		"appid":   {id},
		"l":       {"english"},
		"format":  {"json"},
	})
	if err != nil {
		return nil, err
	}
	status, body, err := c.send(req)
	if err != nil {
		return nil, err
	}
	var out steamPlayerStats
	jsonErr := json.Unmarshal(body, &out)
	if jsonErr == nil && !out.PlayerStats.Success {
		reason := strings.ToLower(out.PlayerStats.Error)
		switch {
		case strings.Contains(reason, "no stats"):
			return nil, nil
		case strings.Contains(reason, "not public"):
			return nil, fmt.Errorf("%w: %s", plugin.ErrBadInput, steamPrivateHint)
		}
	}
	if err := steamStatusError(status, true); err != nil {
		return nil, err
	}
	if jsonErr != nil {
		return nil, fmt.Errorf("%w: steam achievements: %v", plugin.ErrBadResponse, jsonErr)
	}
	ps := out.PlayerStats
	if status == http.StatusOK && !ps.Success {
		return nil, fmt.Errorf("%w: steam refused the achievements", plugin.ErrBadResponse)
	}
	if len(ps.Achievements) > maxAchievements {
		return nil, fmt.Errorf("%w: steam sent too many achievements", plugin.ErrBadResponse)
	}
	list := make([]plugin.Achievement, 0, len(ps.Achievements))
	seen := map[string]bool{}
	for _, a := range ps.Achievements {
		ach := plugin.Achievement{
			Key:         plugin.SingleLine(a.APIName, maxAchievementKeyRunes),
			Name:        plugin.SingleLine(a.Name, maxAchievementNameRunes),
			Description: plugin.SingleLine(a.Description, maxAchievementDescRunes),
			Unlocked:    a.Achieved != 0,
		}
		if ach.Key == "" || seen[ach.Key] {
			continue
		}
		seen[ach.Key] = true
		if ach.Name == "" {
			ach.Name = ach.Key
		}
		// Steam sends 0 for an unlock it has no time of
		if ach.Unlocked && a.UnlockTime > 0 {
			t := time.Unix(a.UnlockTime, 0).UTC()
			ach.UnlockedAt = &t
		}
		list = append(list, ach)
	}
	return list, nil
}
