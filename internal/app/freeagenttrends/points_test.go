package freeagenttrends

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
	mflsync "github.com/tyler180/dynasty-ff-backend/internal/provider/mfl"
)

type fakeScores struct {
	scores []mflsync.SeasonScore
	err    error
}

func (f fakeScores) DefensiveSeasonScores(context.Context, int, string) ([]mflsync.SeasonScore, error) {
	return f.scores, f.err
}

// failingIdentities resolves free agents but fails any lookup that includes
// the given MFL ID, so only the score resolution fails.
type failingIdentities struct {
	fakeIdentities
	failOn string
}

func (f failingIdentities) ResolvePlayers(ctx context.Context, ids []player.ExternalID) (map[player.ExternalID]player.Profile, error) {
	for _, id := range ids {
		if id.Value == f.failOn {
			return nil, errors.New("throttled")
		}
	}
	return f.fakeIdentities.ResolvePlayers(ctx, ids)
}

// pointsService is savedService (free agents lb-1 = MFL 100 and cb-1 = MFL
// 200) plus a rostered linebacker, MFL 900, who is scored but not a free agent.
func pointsService(scores SeasonScoreSource) Service {
	calls := 0
	service := savedService(nil, nil, &calls)
	identities := service.Identities.(fakeIdentities)
	identities[player.ExternalID{Provider: player.ProviderMFL, Value: "900"}] = player.Profile{ID: "rostered-lb", DisplayName: "Rostered"}
	service.Scores = scores
	return service
}

func TestBuildAttachesMFLIDsAndSeasonPoints(t *testing.T) {
	service := pointsService(fakeScores{scores: []mflsync.SeasonScore{
		{MFLID: "100", Points: 96, Games: 8, PointsPerGame: 12},
		{MFLID: "900", Points: 150.5, Games: 10, PointsPerGame: 15.05},
		{MFLID: "777", Points: 40, Games: 4, PointsPerGame: 10}, // unresolved: left out
	}})
	list, err := service.build(context.Background(), 2026, "79286", normalizedSeasons(2026, nil), DefaultGames, DefaultRecencyWeeks)
	if err != nil {
		t.Fatal(err)
	}
	if !list.PointsAvailable || len(list.Trends) != 2 {
		t.Fatalf("points available = %v, trends = %d", list.PointsAvailable, len(list.Trends))
	}
	byID := map[string]SavedTrend{}
	for _, trend := range list.Trends {
		byID[trend.PlayerID] = trend
	}
	lb, cb := byID["lb-1"], byID["cb-1"]
	if lb.MFLPlayerID != "100" || cb.MFLPlayerID != "200" {
		t.Fatalf("MFL IDs = %q, %q", lb.MFLPlayerID, cb.MFLPlayerID)
	}
	if lb.SeasonPoints == nil || *lb.SeasonPoints != (SeasonPoints{Points: 96, Games: 8, PointsPerGame: 12}) {
		t.Fatalf("lb-1 points = %+v", lb.SeasonPoints)
	}
	if cb.SeasonPoints == nil || *cb.SeasonPoints != (SeasonPoints{}) {
		t.Fatalf("an unscored free agent has zero points, got %+v", cb.SeasonPoints)
	}
	if got := list.SeasonPoints["rostered-lb"]; got != (SeasonPoints{MFLPlayerID: "900", Points: 150.5, Games: 10, PointsPerGame: 15.05}) {
		t.Fatalf("rostered player's points = %+v", got)
	}
	if len(list.SeasonPoints) != 2 {
		t.Fatalf("season points table = %+v", list.SeasonPoints)
	}
}

func TestBuildWithoutSeasonPoints(t *testing.T) {
	tests := []struct {
		name    string
		service Service
	}{
		{"no score source", pointsService(nil)},
		{"scores fail to load", pointsService(fakeScores{err: errors.New("MFL down")})},
		{"scores fail to resolve", func() Service {
			service := pointsService(fakeScores{scores: []mflsync.SeasonScore{{MFLID: "900", Points: 1}}})
			service.Identities = failingIdentities{fakeIdentities: service.Identities.(fakeIdentities), failOn: "900"}
			return service
		}()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			list, err := test.service.build(context.Background(), 2026, "79286", normalizedSeasons(2026, nil), DefaultGames, DefaultRecencyWeeks)
			if err != nil {
				t.Fatalf("missing points must not fail the build: %v", err)
			}
			if list.PointsAvailable || len(list.SeasonPoints) != 0 || len(list.Trends) != 2 {
				t.Fatalf("points available = %v, table = %v, trends = %d", list.PointsAvailable, list.SeasonPoints, len(list.Trends))
			}
			for _, trend := range list.Trends {
				if trend.SeasonPoints != nil || trend.MFLPlayerID == "" {
					t.Fatalf("trend %s: points %+v, MFL ID %q", trend.PlayerID, trend.SeasonPoints, trend.MFLPlayerID)
				}
			}
		})
	}
}

func TestTrendJSONCarriesLinksAndPoints(t *testing.T) {
	list, err := pointsService(fakeScores{scores: []mflsync.SeasonScore{{MFLID: "100", Points: 96, Games: 8, PointsPerGame: 12}}}).
		build(context.Background(), 2026, "79286", normalizedSeasons(2026, nil), DefaultGames, DefaultRecencyWeeks)
	if err != nil {
		t.Fatal(err)
	}
	chosen, _ := validatedFilters(Request{Positions: []string{"LB"}})
	result := (Service{Now: func() time.Time { return savedNow }}).filter(list, chosen, true)
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"points_available":true`,
		`"mfl_player_id":"100","season_points":{"points":96,"games":8,"points_per_game":12}`,
	} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("result JSON lacks %s:\n%s", want, encoded)
		}
	}
	if strings.Contains(string(encoded), `"rostered-lb"`) {
		t.Fatal("the league-wide points table belongs in the saved list, not the trends response")
	}
}

func TestAnalyzeRebuildsVersionOneLists(t *testing.T) {
	old, _ := json.Marshal(SavedList{Version: 1, BuiltAt: savedNow, LeagueID: "79286", LeagueSeason: 2026})
	lists := &fakeLists{lists: map[string][]byte{"2026/79286/3": old}}
	calls := 0
	result, err := savedService(lists, nil, &calls).Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286"})
	if err != nil || result.Saved || calls != 1 {
		t.Fatalf("saved = %v, MFL calls = %d, err = %v; a version 1 list lacks MFL IDs and points", result.Saved, calls, err)
	}
}
