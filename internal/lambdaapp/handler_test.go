package lambdaapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyler180/dynasty-ff-backend/internal/app/depthchartsync"
	"github.com/tyler180/dynasty-ff-backend/internal/app/freeagenttrends"
	"github.com/tyler180/dynasty-ff-backend/internal/app/identitysync"
	"github.com/tyler180/dynasty-ff-backend/internal/app/mflingest"
	"github.com/tyler180/dynasty-ff-backend/internal/app/playerstatsync"
	"github.com/tyler180/dynasty-ff-backend/internal/app/rostercomparison"
	"github.com/tyler180/dynasty-ff-backend/internal/app/snapcountsync"
	"github.com/tyler180/dynasty-ff-backend/internal/app/snapshotanalysis"
	"github.com/tyler180/dynasty-ff-backend/internal/domain/league"
	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
	source "github.com/tyler180/dynasty-ff-models/analysis"
)

type fakeSnapshots struct{ snapshot league.Snapshot }

func (f *fakeSnapshots) PutSnapshot(_ context.Context, snapshot league.Snapshot) error {
	f.snapshot = snapshot
	return nil
}
func (f *fakeSnapshots) LatestSnapshot(context.Context, league.ID, league.FranchiseID, int) (league.Snapshot, error) {
	return f.snapshot, nil
}
func (f *fakeSnapshots) SnapshotAt(context.Context, league.ID, league.FranchiseID, int, time.Time) (league.Snapshot, error) {
	return f.snapshot, nil
}

type fakeIdentities struct{ profile player.Profile }

type fakeSyncer struct {
	result  mflingest.Result
	request *mflingest.Request
}

type fakeIdentitySyncer struct{ result identitysync.Result }

type fakeSyncStarter struct{ request *Request }

type fakeAnalyzer struct{ result snapshotanalysis.Result }

type fakeFreeAgentTrendAnalyzer struct {
	result  freeagenttrends.Result
	request *freeagenttrends.Request
	// rebuilds records "season/league" for Rebuild and "snap:season" for
	// RebuildForSnapSeason; rebuildErr fails both.
	rebuilds   *[]string
	rebuildErr error
}

type fakeSnapCounts struct {
	syncSeason int
	result     []history.PlayerGameSnaps
	syncResult snapcountsync.Result
	query      history.SnapQuery
}

type fakePlayerStats struct {
	syncSeason int
	result     []history.PlayerGameStats
	syncResult playerstatsync.Result
	query      history.PlayerStatsQuery
}

type fakeDepthCharts struct {
	syncSeason int
	result     []history.DepthChartObservation
	syncResult depthchartsync.Result
	query      history.DepthChartQuery
}

func (f *fakeDepthCharts) Sync(_ context.Context, request depthchartsync.Request) (depthchartsync.Result, error) {
	f.syncSeason = request.Season
	return f.syncResult, nil
}

func (f *fakeDepthCharts) DepthChartObservations(_ context.Context, query history.DepthChartQuery) ([]history.DepthChartObservation, error) {
	f.query = query
	return f.result, nil
}

func (f *fakePlayerStats) Sync(_ context.Context, request playerstatsync.Request) (playerstatsync.Result, error) {
	f.syncSeason = request.Season
	return f.syncResult, nil
}

func (f *fakePlayerStats) PlayerGameStats(_ context.Context, query history.PlayerStatsQuery) ([]history.PlayerGameStats, error) {
	f.query = query
	return f.result, nil
}

func (f *fakeSnapCounts) Sync(_ context.Context, request snapcountsync.Request) (snapcountsync.Result, error) {
	f.syncSeason = request.Season
	return f.syncResult, nil
}

func (f *fakeSnapCounts) PlayerGameSnaps(_ context.Context, query history.SnapQuery) ([]history.PlayerGameSnaps, error) {
	f.query = query
	return f.result, nil
}

func (f fakeAnalyzer) Analyze(context.Context, snapshotanalysis.Request) (snapshotanalysis.Result, error) {
	return f.result, nil
}

func (f fakeFreeAgentTrendAnalyzer) Analyze(_ context.Context, request freeagenttrends.Request) (freeagenttrends.Result, error) {
	if f.request != nil {
		*f.request = request
	}
	return f.result, nil
}

func (f fakeFreeAgentTrendAnalyzer) Rebuild(_ context.Context, season int, leagueID string) (freeagenttrends.SavedList, error) {
	if f.rebuilds != nil {
		*f.rebuilds = append(*f.rebuilds, fmt.Sprintf("%d/%s", season, leagueID))
	}
	return freeagenttrends.SavedList{}, f.rebuildErr
}

func (f fakeFreeAgentTrendAnalyzer) RebuildForSnapSeason(_ context.Context, season int) ([]string, error) {
	if f.rebuilds != nil {
		*f.rebuilds = append(*f.rebuilds, fmt.Sprintf("snap:%d", season))
	}
	return nil, f.rebuildErr
}

func (f fakeIdentitySyncer) Sync(context.Context, identitysync.Request) (identitysync.Result, error) {
	return f.result, nil
}

func (f fakeSyncStarter) Start(_ context.Context, request Request) error {
	if f.request != nil {
		*f.request = request
	}
	return nil
}

func (f fakeSyncer) Sync(_ context.Context, request mflingest.Request) (mflingest.Result, error) {
	if f.request != nil {
		*f.request = request
	}
	return f.result, nil
}

func (f *fakeIdentities) PutPlayer(_ context.Context, profile player.Profile) error {
	f.profile = profile
	return nil
}
func (f *fakeIdentities) PutAlias(context.Context, identity.Alias) error { return nil }
func (f *fakeIdentities) GetPlayer(context.Context, player.ID) (player.Profile, error) {
	return f.profile, nil
}
func (f *fakeIdentities) ResolvePlayer(context.Context, player.ExternalID) (player.Profile, error) {
	return f.profile, nil
}

func TestHandlerStoresAndReadsSnapshot(t *testing.T) {
	snapshots := &fakeSnapshots{}
	handler, err := New(snapshots, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	want := league.Snapshot{
		League: league.League{ID: "79286", Season: 2026}, Franchise: league.Franchise{ID: "0005"},
		ObservedAt: time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC), Source: "test",
	}
	if _, err := handler.Handle(context.Background(), Request{Action: ActionPutSnapshot, Snapshot: &want}); err != nil {
		t.Fatal(err)
	}
	response, err := handler.Handle(context.Background(), Request{
		Action: ActionLatestSnapshot, LeagueID: "79286", FranchiseID: "0005", Season: 2026,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Snapshot == nil || !response.Snapshot.ObservedAt.Equal(want.ObservedAt) {
		t.Fatalf("response snapshot = %+v, want observed_at %s", response.Snapshot, want.ObservedAt)
	}
}

func TestHandlerStoresAndResolvesIdentity(t *testing.T) {
	identities := &fakeIdentities{}
	handler, err := New(&fakeSnapshots{}, identities)
	if err != nil {
		t.Fatal(err)
	}
	want := player.Profile{ID: "canonical-1", DisplayName: "Test Player"}
	if _, err := handler.Handle(context.Background(), Request{Action: ActionPutPlayer, Player: &want}); err != nil {
		t.Fatal(err)
	}
	response, err := handler.Handle(context.Background(), Request{Action: ActionGetPlayer, PlayerID: want.ID})
	if err != nil {
		t.Fatal(err)
	}
	if response.Player == nil || response.Player.ID != want.ID {
		t.Fatalf("response player = %+v, want %s", response.Player, want.ID)
	}
}

func TestHandlerRunsReadOnlyMFLSync(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	want := league.Snapshot{
		League: league.League{ID: "79286", Season: 2026}, Franchise: league.Franchise{ID: "0005"},
		ObservedAt: time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC), Source: "mfl",
	}
	handler.WithSyncer(fakeSyncer{result: mflingest.Result{Snapshot: want, SyncedAt: want.ObservedAt}})
	response, err := handler.Handle(context.Background(), Request{
		Action: ActionSyncMFL, LeagueID: "79286", FranchiseID: "0005", Season: 2026,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Snapshot == nil || !response.Snapshot.ObservedAt.Equal(want.ObservedAt) {
		t.Fatalf("response snapshot = %+v, want observed_at %s", response.Snapshot, want.ObservedAt)
	}
}

func TestHandlerCanSkipFantasyProsDuringMFLSync(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	var captured mflingest.Request
	handler.WithSyncer(fakeSyncer{request: &captured})
	_, err = handler.Handle(context.Background(), Request{
		Action: ActionSyncMFL, LeagueID: "79286", FranchiseID: "0005", Season: 2026,
		SkipFantasyPros: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !captured.SkipEvaluations {
		t.Fatal("skip_fantasypros was not forwarded to MFL ingestion")
	}
}

func TestHandlerStartsAsynchronousSync(t *testing.T) {
	tests := []struct {
		name          string
		liveDraft     bool
		wantSkipFP    bool
		wantTimeout   int
		wantLiveDraft bool
	}{
		{name: "team refresh by default", wantTimeout: 300},
		{name: "draft day", liveDraft: true, wantSkipFP: true, wantTimeout: 120, wantLiveDraft: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
			if err != nil {
				t.Fatal(err)
			}
			var captured Request
			handler.WithSyncStarter(fakeSyncStarter{request: &captured})
			response, err := handler.Handle(context.Background(), Request{
				Action: ActionStartMFLSync, LeagueID: "79286", FranchiseID: "0005", Season: 2026, LiveDraft: test.liveDraft,
			})
			if err != nil {
				t.Fatal(err)
			}
			if response.Status != "accepted" || captured.Action != ActionSyncMFL ||
				captured.IncludeDraft == nil || !*captured.IncludeDraft ||
				captured.LiveDraft != test.wantLiveDraft || captured.SkipFantasyPros != test.wantSkipFP ||
				captured.TimeoutSeconds != test.wantTimeout {
				t.Fatalf("response/request = %+v / %+v", response, captured)
			}
		})
	}
}

func TestHandlerBootstrapsIdentityBatch(t *testing.T) {
	identities := &fakeIdentities{}
	handler, err := New(&fakeSnapshots{}, identities)
	if err != nil {
		t.Fatal(err)
	}
	response, err := handler.Handle(context.Background(), Request{
		Action:  ActionPutIdentities,
		Players: []player.Profile{{ID: "canonical-1", DisplayName: "Test Player"}},
		Aliases: []identity.Alias{{
			ExternalID: player.ExternalID{Provider: player.ProviderMFL, Value: "15751"},
			PlayerID:   "canonical-1", Source: "test", ResolutionMethod: "manual",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.StoredPlayers != 1 || response.StoredAliases != 1 {
		t.Fatalf("stored players/aliases = %d/%d, want 1/1", response.StoredPlayers, response.StoredAliases)
	}
}

func TestHandlerSyncsIdentities(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	want := identitysync.Result{Complete: true, EligiblePlayers: 42, CreatedPlayers: 40, ExistingPlayers: 2}
	handler.WithIdentitySyncer(fakeIdentitySyncer{result: want})
	response, err := handler.Handle(context.Background(), Request{
		Action: ActionSyncIdentities, Season: 2026, LeagueID: "79286",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != "stored" || response.IdentitySync == nil || response.IdentitySync.EligiblePlayers != want.EligiblePlayers {
		t.Fatalf("identity sync response = %+v", response.IdentitySync)
	}
}

func TestHandlerReportsPartialIdentitySync(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	handler.WithIdentitySyncer(fakeIdentitySyncer{result: identitysync.Result{
		Complete: false, PartialReason: "stopped before deadline", WrittenProfiles: 12,
	}})
	response, err := handler.Handle(context.Background(), Request{
		Action: ActionSyncIdentities, Season: 2026, LeagueID: "79286",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != "partial" || response.IdentitySync == nil || response.IdentitySync.Complete {
		t.Fatalf("response = %+v", response)
	}
}

func TestHandlerAnalyzesLatestSnapshot(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	want := snapshotanalysis.Result{Analysis: source.Analysis{Team: "Team McLean"}}
	handler.WithAnalyzer(fakeAnalyzer{result: want})
	response, err := handler.Handle(context.Background(), Request{
		Action: ActionAnalyze, Season: 2026, LeagueID: "79286", FranchiseID: "0005",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != "ok" || response.Analysis == nil || response.Analysis.Analysis.Team != "Team McLean" {
		t.Fatalf("response = %+v", response)
	}
}

func TestHandlerSyncsAndReadsDefensiveSnapCounts(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	snaps := &fakeSnapCounts{
		syncResult: snapcountsync.Result{Season: 2025, StoredRecords: 1},
		result:     []history.PlayerGameSnaps{{PlayerID: "player-1", Season: 2025, Week: 1, GameID: "game-1", DefenseSnapPct: 0.83, Source: "nflverse-pfr"}},
	}
	handler.WithSnapCounts(snaps, snaps)
	response, err := handler.Handle(context.Background(), Request{Action: ActionSyncSnapCounts, Season: 2025})
	if err != nil || response.SnapCountSync == nil || response.SnapCountSync.StoredRecords != 1 {
		t.Fatalf("sync response/error = %+v / %v", response, err)
	}
	response, err = handler.Handle(context.Background(), Request{
		Action: ActionGetSnapCounts, PlayerIDs: []player.ID{"player-1"}, Seasons: []int{2025}, PositionGroups: []string{"LB"},
	})
	if err != nil || len(response.SnapCounts) != 1 || response.SnapCounts[0].DefenseSnapPct != 0.83 {
		t.Fatalf("query response/error = %+v / %v", response, err)
	}
	if len(snaps.query.PlayerIDs) != 1 || snaps.query.PlayerIDs[0] != "player-1" {
		t.Fatalf("query = %+v", snaps.query)
	}
}

func TestHandlerSyncsAndReadsPlayerStats(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	stats := &fakePlayerStats{
		syncResult: playerstatsync.Result{Season: 2025, StoredRecords: 1},
		result: []history.PlayerGameStats{{
			PlayerID: "player-1", SourcePlayerID: "00-001", Season: 2025, Week: 1,
			GameID: "game-1", Metrics: map[string]float64{"def_sacks": 1.5}, Source: "nflverse-player-stats",
		}},
	}
	handler.WithPlayerStats(stats, stats)
	response, err := handler.Handle(context.Background(), Request{Action: ActionSyncPlayerStats, Season: 2025})
	if err != nil || response.PlayerStatsSync == nil || response.PlayerStatsSync.StoredRecords != 1 {
		t.Fatalf("sync response/error = %+v / %v", response, err)
	}
	response, err = handler.Handle(context.Background(), Request{
		Action: ActionGetPlayerStats, PlayerIDs: []player.ID{"player-1"}, Seasons: []int{2025},
	})
	if err != nil || len(response.PlayerStats) != 1 || response.PlayerStats[0].Metrics["def_sacks"] != 1.5 {
		t.Fatalf("query response/error = %+v / %v", response, err)
	}
}

func TestHandlerSyncsAndReadsDepthCharts(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	charts := &fakeDepthCharts{
		syncResult: depthchartsync.Result{Season: 2026, StoredObservations: 1},
		result: []history.DepthChartObservation{{
			PlayerID: "player-1", SourcePlayerID: "00-001", SourceProvider: "gsis", Season: 2026,
			ObservedAt: time.Date(2026, 9, 8, 0, 0, 0, 0, time.UTC), LastSeenAt: time.Date(2026, 9, 9, 0, 0, 0, 0, time.UTC),
			Team: "PHI", Position: "LDE", DepthRank: 1, Source: "nflverse-depth-charts",
		}},
	}
	handler.WithDepthCharts(charts, charts)
	response, err := handler.Handle(context.Background(), Request{Action: ActionSyncDepthCharts, Season: 2026})
	if err != nil || response.DepthChartSync == nil || response.DepthChartSync.StoredObservations != 1 {
		t.Fatalf("sync response/error = %+v / %v", response, err)
	}
	response, err = handler.Handle(context.Background(), Request{
		Action: ActionGetDepthCharts, PlayerIDs: []player.ID{"player-1"}, Seasons: []int{2026},
	})
	if err != nil || len(response.DepthCharts) != 1 || response.DepthCharts[0].DepthRank != 1 {
		t.Fatalf("query response/error = %+v / %v", response, err)
	}
	if len(charts.query.PlayerIDs) != 1 || charts.query.Seasons[0] != 2026 {
		t.Fatalf("query = %+v", charts.query)
	}
}

func TestHandlerReturnsTopDefensiveFreeAgentTrends(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	var captured freeagenttrends.Request
	handler.WithFreeAgentTrends(fakeFreeAgentTrendAnalyzer{
		request: &captured,
		result:  freeagenttrends.Result{LeagueID: "79286", Trends: nil},
	})
	response, err := handler.Handle(context.Background(), Request{
		Action: ActionTopDefensiveFreeAgentTrends, Season: 2026, LeagueID: "79286",
		Seasons: []int{2023, 2024, 2025}, Limit: 10, Games: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != "ok" || response.DefensiveFreeAgentTrends == nil || response.DefensiveFreeAgentTrends.LeagueID != "79286" {
		t.Fatalf("response = %+v", response)
	}
	if captured.Year != 2026 || captured.LeagueID != "79286" || captured.Limit != 10 || len(captured.Seasons) != 3 || captured.Games != 6 {
		t.Fatalf("captured request = %+v", captured)
	}
}

func TestHandlerRebuildsFreeAgentTrendsAfterSyncs(t *testing.T) {
	snapshot := league.Snapshot{League: league.League{ID: "79286", Season: 2026}}
	tests := []struct {
		name         string
		request      Request
		unchanged    bool
		rebuildErr   error
		wantRebuilds []string
		wantWarning  string
	}{
		{"MFL sync rebuilds the snapshot's league", Request{Action: ActionSyncMFL, LeagueID: "79286"}, false, nil, []string{"2026/79286"}, ""},
		{"failed MFL rebuild is a warning", Request{Action: ActionSyncMFL, LeagueID: "79286"}, false, errors.New("MFL down"), []string{"2026/79286"}, "free-agent trend list not rebuilt: MFL down"},
		{"snap sync with new data rebuilds", Request{Action: ActionSyncSnapCounts, Season: 2025}, false, nil, []string{"snap:2025"}, ""},
		{"unchanged snap sync skips the rebuild", Request{Action: ActionSyncSnapCounts, Season: 2025}, true, nil, nil, ""},
		{"failed snap rebuild is a warning", Request{Action: ActionSyncSnapCounts, Season: 2025}, false, errors.New("throttled"), []string{"snap:2025"}, "free-agent trend lists not rebuilt: throttled"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
			if err != nil {
				t.Fatal(err)
			}
			handler.WithSyncer(fakeSyncer{result: mflingest.Result{Snapshot: snapshot}})
			snaps := &fakeSnapCounts{syncResult: snapcountsync.Result{Season: 2025, Unchanged: test.unchanged}}
			handler.WithSnapCounts(snaps, snaps)
			var rebuilds []string
			handler.WithFreeAgentTrends(fakeFreeAgentTrendAnalyzer{rebuilds: &rebuilds, rebuildErr: test.rebuildErr})
			response, err := handler.Handle(context.Background(), test.request)
			if err != nil {
				t.Fatalf("a rebuild must not fail the sync: %v", err)
			}
			if response.Status != "stored" {
				t.Fatalf("status = %q", response.Status)
			}
			if !slices.Equal(rebuilds, test.wantRebuilds) {
				t.Fatalf("rebuilds = %v, want %v", rebuilds, test.wantRebuilds)
			}
			if test.wantWarning == "" && len(response.Warnings) != 0 || test.wantWarning != "" && !slices.Contains(response.Warnings, test.wantWarning) {
				t.Fatalf("warnings = %v, want %q", response.Warnings, test.wantWarning)
			}
		})
	}
}

type fakeRosterComparer struct {
	request *rostercomparison.Request
	err     error
}

func (f fakeRosterComparer) Compare(_ context.Context, request rostercomparison.Request) (rostercomparison.Result, error) {
	*f.request = request
	return rostercomparison.Result{LeagueID: request.LeagueID, FranchiseID: request.FranchiseID}, f.err
}

func TestHandlerReturnsDefensiveRosterComparison(t *testing.T) {
	handler, err := New(&fakeSnapshots{}, &fakeIdentities{})
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Action: ActionDefensiveRosterComparison, Season: 2026, LeagueID: "79286", FranchiseID: "0005", Games: 5}
	if _, err := handler.Handle(context.Background(), request); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured err = %v", err)
	}

	var captured rostercomparison.Request
	handler.WithRosterComparison(fakeRosterComparer{request: &captured})
	response, err := handler.Handle(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if captured != (rostercomparison.Request{Season: 2026, LeagueID: "79286", FranchiseID: "0005", Games: 5}) {
		t.Fatalf("request = %+v", captured)
	}
	if response.Status != "ok" || response.DefensiveRoster == nil || response.DefensiveRoster.FranchiseID != "0005" {
		t.Fatalf("response = %+v", response)
	}

	handler.WithRosterComparison(fakeRosterComparer{request: &captured, err: errors.New("no snapshot")})
	if _, err := handler.Handle(context.Background(), request); err == nil || err.Error() != "no snapshot" {
		t.Fatalf("failing comparer err = %v", err)
	}
}
