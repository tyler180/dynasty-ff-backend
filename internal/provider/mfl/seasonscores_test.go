package mflsync

import (
	"slices"
	"testing"
)

func TestDefensiveSeasonScores(t *testing.T) {
	players := map[string]any{"players": map[string]any{"player": []any{
		map[string]any{"id": "100", "name": "Wilson, Marco", "position": "CB"},
		map[string]any{"id": "200", "name": "Boettcher, Bryce", "position": "LB"},
		map[string]any{"id": "300", "name": "Allen, Josh", "position": "QB"},
		map[string]any{"id": "400", "name": "Moore, Derrick", "position": "DE"},
		map[string]any{"id": "500", "name": "Newton, Josh", "position": "CB"},
	}}}
	totals := map[string]any{"playerScores": map[string]any{"playerScore": []any{
		map[string]any{"id": "100", "score": "84.5"},
		map[string]any{"id": "200", "score": "120"},
		map[string]any{"id": "300", "score": "250.2"}, // offense: left out
		map[string]any{"id": "400", "score": "0"},     // scored nothing, no average
		map[string]any{"id": "600", "score": "10"},    // not in get_players: left out
	}}}
	averages := map[string]any{"playerScores": map[string]any{"playerScore": []any{
		map[string]any{"id": "100", "score": "8.45"},
		map[string]any{"id": "200", "score": "12"},
		map[string]any{"id": "300", "score": "25.02"},
	}}}
	got := DefensiveSeasonScores(players, totals, averages)
	want := []SeasonScore{
		{MFLID: "100", Points: 84.5, Games: 10, PointsPerGame: 8.45},
		{MFLID: "200", Points: 120, Games: 10, PointsPerGame: 12},
		{MFLID: "400", Points: 0},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("scores = %+v\nwant %+v", got, want)
	}
	if empty := DefensiveSeasonScores(players, map[string]any{}, map[string]any{}); len(empty) != 0 {
		t.Fatalf("no totals should give no scores, got %+v", empty)
	}
}
