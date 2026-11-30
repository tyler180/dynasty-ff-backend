package freeagenttrends

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
)

func TestWindowSettings(t *testing.T) {
	tests := []struct {
		games, confirming, recencyWeeks int
	}{
		{3, 2, 6}, {4, 3, 7}, {5, 4, 8}, {6, 4, 9}, {7, 5, 10}, {8, 6, 11},
	}
	for _, test := range tests {
		config := UsageConfig(test.games)
		if config.BaselineGames != test.games || config.RecentGames != test.games || config.MinimumConfirmingGames != test.confirming {
			t.Errorf("UsageConfig(%d) = %+v, want %d vs %d games confirmed by %d", test.games, config, test.games, test.games, test.confirming)
		}
		if got := RecencyWeeksFor(test.games); got != test.recencyWeeks {
			t.Errorf("RecencyWeeksFor(%d) = %d, want %d", test.games, got, test.recencyWeeks)
		}
	}
	if RecencyWeeksFor(DefaultGames) != DefaultRecencyWeeks {
		t.Fatal("the default window's recency must stay the published default")
	}
}

func TestNormalizedGames(t *testing.T) {
	for _, test := range []struct {
		games, want int
		err         bool
	}{
		{0, DefaultGames, false}, {3, 3, false}, {8, 8, false},
		{2, 0, true}, {9, 0, true}, {-1, 0, true},
	} {
		got, err := NormalizedGames(test.games)
		if got != test.want || (err != nil) != test.err {
			t.Errorf("NormalizedGames(%d) = %d, %v", test.games, got, err)
		}
	}
}

func TestAnalyzeRejectsGamesOutsideTheRange(t *testing.T) {
	calls := 0
	for _, games := range []int{2, 9} {
		_, err := savedService(&fakeLists{}, nil, &calls).Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286", Games: games})
		if err == nil || !strings.Contains(err.Error(), "games must be between 3 and 8") {
			t.Fatalf("games %d: err = %v", games, err)
		}
	}
	if calls != 0 {
		t.Fatalf("MFL calls = %d; validation should come first", calls)
	}
}

func TestAnalyzeServesEveryWindowFromOneRebuild(t *testing.T) {
	lists := &fakeLists{}
	calls := 0
	service := savedService(lists, nil, &calls)

	// A first request for any window builds and saves all six from one load.
	five, err := service.Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286", Games: 5})
	if err != nil {
		t.Fatal(err)
	}
	if five.Saved || calls != 1 || !slices.Equal(lists.puts, everyWindow(2026, "79286")) {
		t.Fatalf("saved = %v, MFL calls = %d, puts = %v", five.Saved, calls, lists.puts)
	}
	if five.Games != 5 || five.Config.BaselineGames != 5 || five.Config.RecentGames != 5 || five.Config.MinimumConfirmingGames != 4 {
		t.Fatalf("games = %d, config = %+v", five.Games, five.Config)
	}
	if five.RecencyWindow == nil || five.RecencyWindow.Weeks != 8 {
		t.Fatalf("recency window = %+v, want 8 weeks", five.RecencyWindow)
	}

	// Every other window now comes from its saved list.
	for games := MinGames; games <= MaxGames; games++ {
		result, err := service.Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286", Games: games})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Saved || result.Games != games || result.Config.RecentGames != games {
			t.Fatalf("games %d: saved = %v, games = %d, config = %+v", games, result.Saved, result.Games, result.Config)
		}
	}
	if calls != 1 {
		t.Fatalf("MFL calls = %d, want the one rebuild", calls)
	}

	// Each file holds its own window.
	for games := MinGames; games <= MaxGames; games++ {
		var saved SavedList
		if err := json.Unmarshal(lists.lists[listKeyFor(2026, "79286", games)], &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Games != games || saved.Config.RecentGames != games {
			t.Fatalf("games-%d file holds games %d, config %+v", games, saved.Games, saved.Config)
		}
	}
}

func TestWindowsAnalyzeDifferently(t *testing.T) {
	calls := 0
	service := savedService(&fakeLists{}, nil, &calls)
	// savedService's players have six games: enough for 3 vs 3, but 4 vs 4
	// needs eight, so the longer window finds no rise.
	three, err := service.Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286", Games: 3})
	if err != nil {
		t.Fatal(err)
	}
	four, err := service.Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286", Games: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(three.Trends) != 2 || len(four.Trends) != 0 {
		t.Fatalf("3-game trends = %d, 4-game trends = %d", len(three.Trends), len(four.Trends))
	}
}

func TestAnalyzeSavesOnlyEachWindowsDefaultRecency(t *testing.T) {
	weeks := func(value int) *int { return &value }
	tests := []struct {
		name  string
		games int
		weeks *int
		saves bool
	}{
		{"5 games with its default 8 weeks", 5, weeks(8), true},
		{"5 games with the 3-game default of 6 weeks", 5, weeks(6), false},
		{"8 games with recency off", 8, weeks(0), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			lists := &fakeLists{}
			calls := 0
			result, err := savedService(lists, nil, &calls).Analyze(context.Background(), Request{
				Year: 2026, LeagueID: "79286", Games: test.games, RecencyWeeks: test.weeks,
			})
			if err != nil {
				t.Fatal(err)
			}
			if saved := len(lists.puts) > 0; saved != test.saves || result.Games != test.games {
				t.Fatalf("puts = %v, games = %d", lists.puts, result.Games)
			}
		})
	}
}

func TestStaleByRecencyChecksTheLastNGames(t *testing.T) {
	window := RecencyWindow{Weeks: 8, FromSeason: 2026, FromWeek: 4}
	// The last three games are recent; the fourth and fifth are not.
	games := []history.PlayerGameSnaps{
		game("p", 2026, 1, "REG"), game("p", 2026, 2, "REG"),
		game("p", 2026, 9, "REG"), game("p", 2026, 10, "REG"), game("p", 2026, 11, "REG"),
	}
	for _, test := range []struct {
		games int
		stale bool
	}{{3, false}, {4, true}, {5, true}} {
		if _, stale := staleByRecency(games, window, test.games)["p"]; stale != test.stale {
			t.Errorf("%d games: stale = %v, want %v", test.games, stale, test.stale)
		}
	}
}
