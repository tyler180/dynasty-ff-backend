package rostercomparison

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyler180/dynasty-ff-backend/internal/app/freeagenttrends"
	"github.com/tyler180/dynasty-ff-backend/internal/domain/league"
	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
)

type fakeSnapshots struct {
	snapshot league.Snapshot
	err      error
	asked    string
}

func (f *fakeSnapshots) LatestSnapshot(_ context.Context, leagueID league.ID, franchiseID league.FranchiseID, season int) (league.Snapshot, error) {
	f.asked = fmt.Sprintf("%s/%s/%d", leagueID, franchiseID, season)
	return f.snapshot, f.err
}

type fakePlayers struct {
	profiles map[player.ID]player.Profile
	err      error
}

func (f fakePlayers) GetPlayer(_ context.Context, id player.ID) (player.Profile, error) {
	if f.err != nil {
		return player.Profile{}, f.err
	}
	profile, ok := f.profiles[id]
	if !ok {
		return player.Profile{}, errors.New("player not found")
	}
	return profile, nil
}

type fakeSnaps struct {
	facts   []history.PlayerGameSnaps
	err     error
	queries []history.SnapQuery
}

func (f *fakeSnaps) PlayerGameSnaps(_ context.Context, query history.SnapQuery) ([]history.PlayerGameSnaps, error) {
	f.queries = append(f.queries, query)
	return f.facts, f.err
}

type fakePoints struct {
	points    map[player.ID]freeagenttrends.SeasonPoints
	available bool
	err       error
}

func (f fakePoints) SeasonPoints(context.Context, int, string) (map[player.ID]freeagenttrends.SeasonPoints, bool, error) {
	return f.points, f.available, f.err
}

var now = time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)

// rising gives a player six 2026 games whose snap share climbs from about
// 17% to 90%, so the model calls him rising.
func rising(id player.ID, group, pfrID string) []history.PlayerGameSnaps {
	facts := make([]history.PlayerGameSnaps, 0, 6)
	for week, snaps := range []int{10, 12, 14, 50, 52, 54} {
		facts = append(facts, history.PlayerGameSnaps{
			PlayerID: id, GameID: fmt.Sprintf("2026_%02d_%s", week+1, id), Season: 2026, Week: week + 1, GameType: "REG",
			PositionGroup: group, DefenseSnaps: snaps, TeamDefenseSnaps: 60, DefenseSnapPct: float64(snaps) / 60,
			SourcePlayerID: pfrID,
		})
	}
	return facts
}

func testService() (Service, *fakeSnapshots, *fakeSnaps) {
	born := time.Date(2000, time.March, 1, 0, 0, 0, 0, time.UTC)
	snapshots := &fakeSnapshots{snapshot: league.Snapshot{
		ObservedAt: now.Add(-time.Hour),
		Roster: []league.RosterAssignment{
			{PlayerID: "qb", Position: "QB", Status: league.RosterActive},
			{PlayerID: "s-taxi", Position: "S", Status: league.RosterTaxi, NFLTeam: "SEA"},
			{PlayerID: "lb-active", Position: "lb", Status: league.RosterActive, NFLTeam: "DAL"},
			{PlayerID: "de-ir", Position: "DE", Status: league.RosterInjuredReserve},
			{PlayerID: "cb-active", Position: "CB", Status: league.RosterActive},
		},
	}}
	profiles := map[player.ID]player.Profile{
		"s-taxi":    {ID: "s-taxi", DisplayName: "Taxi Safety"},
		"lb-active": {ID: "lb-active", DisplayName: "Active Backer", BirthDate: &born},
		"de-ir":     {ID: "de-ir", DisplayName: "Hurt End"},
		"cb-active": {ID: "cb-active", DisplayName: "Active Corner"},
	}
	snaps := &fakeSnaps{facts: append(rising("lb-active", "LB", "BackAc00"), rising("cb-active", "DB", "CornAc00")...)}
	return Service{
		Snapshots: snapshots, Players: fakePlayers{profiles: profiles}, Snaps: snaps,
		Points: fakePoints{available: true, points: map[player.ID]freeagenttrends.SeasonPoints{
			"lb-active": {MFLPlayerID: "900", Points: 150.5, Games: 10, PointsPerGame: 15.05},
			"cb-active": {MFLPlayerID: "901", Points: 60, Games: 10, PointsPerGame: 6},
		}},
		Now: func() time.Time { return now },
	}, snapshots, snaps
}

func compare(t *testing.T, service Service) Result {
	t.Helper()
	result, err := service.Compare(context.Background(), Request{Season: 2026, LeagueID: " 79286 ", FranchiseID: "0005"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCompareUsesTheRequestedWindow(t *testing.T) {
	service, _, _ := testService()
	request := Request{Season: 2026, LeagueID: "79286", FranchiseID: "0005"}

	defaulted, err := service.Compare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if defaulted.Games != 3 || defaulted.Config.RecentGames != 3 || defaulted.Config.MinimumConfirmingGames != 2 {
		t.Fatalf("default games = %d, config = %+v", defaulted.Games, defaulted.Config)
	}

	// Six games of data cover 3 vs 3 but not 4 vs 4.
	request.Games = 4
	four, err := service.Compare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if four.Games != 4 || four.Config.BaselineGames != 4 || four.Config.RecentGames != 4 || four.Config.MinimumConfirmingGames != 3 {
		t.Fatalf("games = %d, config = %+v", four.Games, four.Config)
	}
	signals := func(result Result) map[string]string {
		bySignal := map[string]string{}
		for _, rostered := range result.Players {
			bySignal[rostered.PlayerID] = rostered.Signal
		}
		return bySignal
	}
	if got := signals(defaulted)["lb-active"]; got != "rising" {
		t.Fatalf("3-game signal = %q, want rising", got)
	}
	if got := signals(four)["lb-active"]; got != "insufficient_data" {
		t.Fatalf("4-game signal = %q, want insufficient_data", got)
	}

	request.Games = 9
	if _, err := service.Compare(context.Background(), request); err == nil || !strings.Contains(err.Error(), "games must be between 3 and 8") {
		t.Fatalf("games 9 err = %v", err)
	}
}

func TestCompareReportsEveryRosteredDefender(t *testing.T) {
	service, snapshots, snaps := testService()
	result := compare(t, service)
	if snapshots.asked != "79286/0005/2026" {
		t.Fatalf("snapshot asked for %s", snapshots.asked)
	}
	ids := make([]string, 0, len(result.Players))
	for _, rostered := range result.Players {
		ids = append(ids, rostered.PlayerID)
	}
	// Grouped DL, LB, DB, then by position and name; the QB is left out and
	// every status is kept.
	if want := []string{"de-ir", "lb-active", "cb-active", "s-taxi"}; !slices.Equal(ids, want) {
		t.Fatalf("players = %v, want %v", ids, want)
	}
	if len(snaps.queries) != 1 || !slices.Equal(snaps.queries[0].Seasons, []int{2024, 2025, 2026}) || len(snaps.queries[0].PlayerIDs) != 4 {
		t.Fatalf("snap queries = %+v", snaps.queries)
	}
	if !result.PointsAvailable || result.SnapshotObservedAt != now.Add(-time.Hour) || result.FranchiseID != "0005" || result.LeagueID != "79286" {
		t.Fatalf("result = %+v", result)
	}

	byID := map[string]Player{}
	for _, rostered := range result.Players {
		byID[rostered.PlayerID] = rostered
	}
	lb := byID["lb-active"]
	if lb.Name != "Active Backer" || lb.Position != "LB" || lb.PositionGroup != "LB" || lb.Status != "active" || lb.NFLTeam != "DAL" {
		t.Fatalf("lb = %+v", lb)
	}
	if lb.Signal != "rising" || lb.Age == nil || *lb.Age != 26 || lb.PFRPlayerID != "BackAc00" || lb.MFLPlayerID != "900" {
		t.Fatalf("lb trend = signal %s age %v PFR %q MFL %q", lb.Signal, lb.Age, lb.PFRPlayerID, lb.MFLPlayerID)
	}
	if lb.SeasonPoints == nil || *lb.SeasonPoints != (freeagenttrends.SeasonPoints{Points: 150.5, Games: 10, PointsPerGame: 15.05}) {
		t.Fatalf("lb points = %+v", lb.SeasonPoints)
	}
	taxi := byID["s-taxi"]
	if taxi.Status != "taxi" || taxi.Signal == "rising" || taxi.MFLPlayerID != "" || taxi.SeasonPoints == nil || *taxi.SeasonPoints != (freeagenttrends.SeasonPoints{}) {
		t.Fatalf("an unscored taxi player with no snaps = %+v (points %+v)", taxi, taxi.SeasonPoints)
	}
	if byID["de-ir"].Status != "injured_reserve" {
		t.Fatalf("IR status = %q", byID["de-ir"].Status)
	}
}

func TestCompareWithoutPoints(t *testing.T) {
	tests := map[string]PointsSource{
		"no points source":  nil,
		"points failing":    fakePoints{err: errors.New("MFL down")},
		"points not loaded": fakePoints{available: false},
	}
	for name, points := range tests {
		t.Run(name, func(t *testing.T) {
			service, _, _ := testService()
			service.Points = points
			result := compare(t, service)
			if result.PointsAvailable || len(result.Players) != 4 {
				t.Fatalf("points available = %v, players = %d", result.PointsAvailable, len(result.Players))
			}
			for _, rostered := range result.Players {
				if rostered.SeasonPoints != nil || rostered.MFLPlayerID != "" {
					t.Fatalf("%s: points %+v, MFL %q", rostered.PlayerID, rostered.SeasonPoints, rostered.MFLPlayerID)
				}
			}
		})
	}
}

func TestCompareWithNoDefenders(t *testing.T) {
	service, snapshots, snaps := testService()
	snapshots.snapshot.Roster = []league.RosterAssignment{{PlayerID: "qb", Position: "QB"}}
	result := compare(t, service)
	if result.Players == nil || len(result.Players) != 0 || len(snaps.queries) != 0 {
		t.Fatalf("players = %#v, snap queries = %d", result.Players, len(snaps.queries))
	}
}

func TestCompareFailures(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Service, *fakeSnapshots, *fakeSnaps)
		request Request
		wantErr string
	}{
		{"season before snap data", nil, Request{Season: 2011, LeagueID: "79286", FranchiseID: "0005"}, "season must be between 2012 and 2100"},
		{"franchise", nil, Request{Season: 2026, LeagueID: "79286", FranchiseID: " "}, "league and franchise IDs are required"},
		{"snapshot", func(_ *Service, s *fakeSnapshots, _ *fakeSnaps) { s.err = errors.New("no snapshot") }, Request{}, "load latest league snapshot: no snapshot"},
		{"profile", func(s *Service, _ *fakeSnapshots, _ *fakeSnaps) {
			s.Players = fakePlayers{err: errors.New("throttled")}
		}, Request{}, "load rostered player"},
		{"snaps", func(_ *Service, _ *fakeSnapshots, s *fakeSnaps) { s.err = errors.New("throttled") }, Request{}, "load rostered players' snap facts: throttled"},
		{"missing repositories", func(s *Service, _ *fakeSnapshots, _ *fakeSnaps) { s.Snaps = nil }, Request{}, "repositories are required"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, snapshots, snaps := testService()
			if test.mutate != nil {
				test.mutate(&service, snapshots, snaps)
			}
			request := test.request
			if request.Season == 0 {
				request = Request{Season: 2026, LeagueID: "79286", FranchiseID: "0005"}
			}
			_, err := service.Compare(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("err = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestCompareNeverQueriesBeforeTheSnapFeed(t *testing.T) {
	for season, want := range map[int][]int{2012: {2012}, 2013: {2012, 2013}, 2014: {2012, 2013, 2014}} {
		service, _, snaps := testService()
		if _, err := service.Compare(context.Background(), Request{Season: season, LeagueID: "79286", FranchiseID: "0005"}); err != nil {
			t.Fatalf("season %d: %v", season, err)
		}
		if len(snaps.queries) != 1 || !slices.Equal(snaps.queries[0].Seasons, want) {
			t.Fatalf("season %d snap seasons = %+v, want %v", season, snaps.queries, want)
		}
		if err := snaps.queries[0].Validate(); err != nil {
			t.Fatalf("season %d query is invalid: %v", season, err)
		}
	}
}
