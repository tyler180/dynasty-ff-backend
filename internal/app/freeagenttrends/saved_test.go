package freeagenttrends

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
	mflsync "github.com/tyler180/dynasty-ff-backend/internal/provider/mfl"
	"github.com/tyler180/dynasty-ff-models/usage"
)

type fakeLists struct {
	lists  map[string][]byte
	puts   []string
	getErr error
	putErr error
}

// listKeyFor is "season/league/games".
func listKeyFor(season int, leagueID string, games int) string {
	return fmt.Sprintf("%d/%s/%d", season, leagueID, games)
}

// everyWindow is the keys a full rebuild saves, in order.
func everyWindow(season int, leagueID string) []string {
	var keys []string
	for games := MinGames; games <= MaxGames; games++ {
		keys = append(keys, listKeyFor(season, leagueID, games))
	}
	return keys
}

func (f *fakeLists) GetTrendList(_ context.Context, season int, leagueID string, games int) ([]byte, bool, error) {
	if f.getErr != nil {
		return nil, false, f.getErr
	}
	payload, ok := f.lists[listKeyFor(season, leagueID, games)]
	return payload, ok, nil
}

func (f *fakeLists) PutTrendList(_ context.Context, season int, leagueID string, games int, payload []byte) error {
	f.puts = append(f.puts, listKeyFor(season, leagueID, games))
	if f.putErr != nil {
		return f.putErr
	}
	if f.lists == nil {
		f.lists = map[string][]byte{}
	}
	f.lists[listKeyFor(season, leagueID, games)] = payload
	return nil
}

func (f *fakeLists) TrendListLeagues(_ context.Context, season int) ([]string, error) {
	var leagues []string
	for key := range f.lists {
		if rest, ok := strings.CutPrefix(key, fmt.Sprintf("%d/", season)); ok {
			league, _, _ := strings.Cut(rest, "/")
			if !slices.Contains(leagues, league) {
				leagues = append(leagues, league)
			}
		}
	}
	slices.Sort(leagues)
	return leagues, nil
}

type fakeClock struct {
	latest time.Time
	err    error
}

func (f fakeClock) LatestSnapshotTime(context.Context, int, string) (time.Time, bool, error) {
	return f.latest, !f.latest.IsZero(), f.err
}

// countingFreeAgents counts MFL loads and can fail one league.
type countingFreeAgents struct {
	agents   fakeFreeAgents
	calls    *int
	failFor  string
	failWith error
}

func (f countingFreeAgents) DefensiveFreeAgents(ctx context.Context, year int, leagueID string) ([]mflsync.DefensiveFreeAgent, error) {
	*f.calls++
	if leagueID == f.failFor {
		return nil, f.failWith
	}
	return f.agents.DefensiveFreeAgents(ctx, year, leagueID)
}

var savedNow = time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)

// savedService has two rising 2025 free agents and a schedule covering their
// games, so the default six-week recency window keeps both.
func savedService(lists ListStore, clock SnapshotClock, calls *int) Service {
	snaps := &fakeSnaps{}
	for _, id := range []player.ID{"lb-1", "cb-1"} {
		for week, count := range []int{10, 12, 14, 50, 52, 54} {
			fact := snapFact(id, week+1, count)
			fact.GameID = string(id) + fact.GameID
			snaps.facts = append(snaps.facts, fact)
		}
	}
	born := time.Date(2000, time.March, 1, 0, 0, 0, 0, time.UTC)
	return Service{
		FreeAgents: countingFreeAgents{calls: calls, agents: fakeFreeAgents{
			{MFLID: "100", Position: "LB", PositionGroup: "LB"},
			{MFLID: "200", Position: "CB", PositionGroup: "DB"},
		}},
		Identities: fakeIdentities{
			{Provider: player.ProviderMFL, Value: "100"}: {ID: "lb-1", DisplayName: "Linebacker", BirthDate: &born},
			{Provider: player.ProviderMFL, Value: "200"}: {ID: "cb-1", DisplayName: "Corner"},
		},
		Snaps: snaps, Schedule: &fakeSchedule{games: weeksPlayed(2025, 1, 6, "REG")},
		Lists: lists, Snapshots: clock,
		Now: func() time.Time { return savedNow },
	}
}

func TestAnalyzeSavesThenReadsTheList(t *testing.T) {
	lists := &fakeLists{}
	calls := 0
	service := savedService(lists, fakeClock{latest: savedNow.Add(-time.Hour)}, &calls)
	request := Request{Year: 2026, LeagueID: "79286"}

	first, err := service.Analyze(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if first.Saved || calls != 1 || !slices.Equal(lists.puts, everyWindow(2026, "79286")) {
		t.Fatalf("first request: saved = %v, MFL calls = %d, puts = %v", first.Saved, calls, lists.puts)
	}
	second, err := service.Analyze(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Saved || calls != 1 || len(lists.puts) != 6 {
		t.Fatalf("second request: saved = %v, MFL calls = %d, puts = %v", second.Saved, calls, lists.puts)
	}
	if !second.ListBuiltAt.Equal(savedNow) || len(second.Trends) != 2 || second.ResolvedPlayers != 2 || second.Config.RecentGames != first.Config.RecentGames {
		t.Fatalf("saved result = %+v", second)
	}
	if !sameJSON(t, first.Trends, second.Trends) {
		t.Fatalf("saved trends differ:\n%+v\n%+v", first.Trends, second.Trends)
	}
}

func TestAnalyzeRebuildsUnusableSavedLists(t *testing.T) {
	current := func(mutate func(*SavedList)) []byte {
		list := SavedList{Version: savedListVersion, BuiltAt: savedNow.Add(-time.Hour), LeagueID: "79286", LeagueSeason: 2026, Games: 3}
		mutate(&list)
		payload, _ := json.Marshal(list)
		return payload
	}
	tests := []struct {
		name    string
		payload []byte
		clock   fakeClock
		getErr  error
		rebuilt bool
	}{
		{"current list is used", current(func(*SavedList) {}), fakeClock{latest: savedNow.Add(-2 * time.Hour)}, nil, false},
		{"older than the newest snapshot", current(func(*SavedList) {}), fakeClock{latest: savedNow.Add(-time.Minute)}, nil, true},
		{"snapshot check failing keeps the list", current(func(*SavedList) {}), fakeClock{err: errors.New("S3 down")}, nil, false},
		{"old version", current(func(l *SavedList) { l.Version = 0 }), fakeClock{}, nil, true},
		{"another league's list", current(func(l *SavedList) { l.LeagueID = "11111" }), fakeClock{}, nil, true},
		{"another window's list", current(func(l *SavedList) { l.Games = 5 }), fakeClock{}, nil, true},
		{"corrupt", []byte("{not json"), fakeClock{}, nil, true},
		{"unreadable", nil, fakeClock{}, errors.New("access denied"), true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			lists := &fakeLists{getErr: test.getErr, lists: map[string][]byte{}}
			if test.payload != nil {
				lists.lists["2026/79286/3"] = test.payload
			}
			calls := 0
			result, err := savedService(lists, test.clock, &calls).Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286"})
			if err != nil {
				t.Fatal(err)
			}
			if rebuilt := calls == 1; rebuilt != test.rebuilt || result.Saved == test.rebuilt {
				t.Fatalf("rebuilt = %v (saved %v), want rebuilt %v", rebuilt, result.Saved, test.rebuilt)
			}
		})
	}
}

func TestAnalyzeBuildsNonDefaultRequestsWithoutSaving(t *testing.T) {
	weeks := func(value int) *int { return &value }
	for name, request := range map[string]Request{
		"other recency": {Year: 2026, LeagueID: "79286", RecencyWeeks: weeks(4)},
		"other seasons": {Year: 2026, LeagueID: "79286", Seasons: []int{2025}},
	} {
		t.Run(name, func(t *testing.T) {
			lists := &fakeLists{}
			calls := 0
			result, err := savedService(lists, nil, &calls).Analyze(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if result.Saved || calls != 1 || len(lists.puts) != 0 {
				t.Fatalf("saved = %v, MFL calls = %d, puts = %v", result.Saved, calls, lists.puts)
			}
		})
	}
	// The defaults spelled out are still the default build.
	lists := &fakeLists{}
	calls := 0
	if _, err := savedService(lists, nil, &calls).Analyze(context.Background(), Request{
		Year: 2026, LeagueID: "79286", Seasons: []int{2026, 2024, 2025}, RecencyWeeks: weeks(DefaultRecencyWeeks),
	}); err != nil || len(lists.puts) != 6 {
		t.Fatalf("explicit defaults: puts = %v, err = %v", lists.puts, err)
	}
}

func TestAnalyzeStillAnswersWhenTheSaveFails(t *testing.T) {
	calls := 0
	result, err := savedService(&fakeLists{putErr: errors.New("access denied")}, nil, &calls).Analyze(
		context.Background(), Request{Year: 2026, LeagueID: "79286"})
	if err != nil || len(result.Trends) != 2 {
		t.Fatalf("trends = %d, err = %v", len(result.Trends), err)
	}
}

func TestRebuildForSnapSeason(t *testing.T) {
	lists := &fakeLists{lists: map[string][]byte{
		"2024/1/3": {1}, "2025/79286/3": {1}, "2026/79286/3": {1}, "2026/bad/3": {1}, "2027/2/3": {1}, "2028/3/3": {1},
	}}
	calls := 0
	service := savedService(lists, nil, &calls)
	agents := service.FreeAgents.(countingFreeAgents)
	agents.failFor, agents.failWith = "bad", errors.New("MFL down")
	service.FreeAgents = agents
	// The 2027 list's recency window needs a 2026 or 2027 schedule.
	service.Schedule = &fakeSchedule{games: append(weeksPlayed(2025, 1, 6, "REG"), weeksPlayed(2027, 1, 1, "REG")...)}

	rebuilt, err := service.RebuildForSnapSeason(context.Background(), 2025)
	if err == nil || !strings.Contains(err.Error(), "rebuild 2026/bad free-agent trend list: load MFL defensive free agents: MFL down") {
		t.Fatalf("err = %v", err)
	}
	// 2024 and 2028 lists do not use 2025 snaps; the failing league does not stop the rest.
	if want := []string{"2025/79286", "2026/79286", "2027/2"}; !slices.Equal(rebuilt, want) {
		t.Fatalf("rebuilt = %v, want %v", rebuilt, want)
	}
	for _, key := range everyWindow(2026, "79286") {
		if payload := lists.lists[key]; len(payload) == 0 || payload[0] != '{' {
			t.Fatalf("%s was not rewritten", key)
		}
	}

	if rebuilt, err := (Service{}).RebuildForSnapSeason(context.Background(), 2025); rebuilt != nil || err != nil {
		t.Fatalf("without a store: rebuilt = %v, err = %v", rebuilt, err)
	}
}

// filterList holds one rising player per position, ages 27, 28 and 29 and two
// with no birthdate, ranked in this order.
func filterList() SavedList {
	trend := func(id, position, group, birthDate string) SavedTrend {
		return SavedTrend{Trend: Trend{PlayerTrend: usage.PlayerTrend{PlayerID: id, Position: position, PositionGroup: group}}, BirthDate: birthDate}
	}
	return SavedList{Trends: []SavedTrend{
		trend("de-27", "DE", "DL", "1999-06-01"),
		trend("dt-28", "DT", "DL", "1998-06-01"),
		trend("lb-29", "LB", "LB", "1997-06-01"),
		trend("cb-unknown", "CB", "DB", ""),
		trend("s-unknown", "S", "DB", "not-a-date"),
	}}
}

func trendPlayerIDs(trends []Trend) []string {
	ids := make([]string, 0, len(trends))
	for _, trend := range trends {
		ids = append(ids, trend.PlayerID)
	}
	return ids
}

func TestFilterAges(t *testing.T) {
	unknown := []string{"cb-unknown", "s-unknown"}
	with := func(ids ...string) []string { return append(ids, unknown...) }
	tests := []struct {
		name         string
		request      Request
		want         []string
		wantExcluded int
	}{
		{"no age filter", Request{}, with("de-27", "dt-28", "lb-29"), 0},
		{"< 28", Request{Age: 28, AgeOp: AgeLessThan}, with("de-27"), 2},
		{"<= 28", Request{Age: 28, AgeOp: AgeLessThanOrEqual}, with("de-27", "dt-28"), 1},
		{"> 28", Request{Age: 28, AgeOp: AgeGreaterThan}, with("lb-29"), 2},
		{">= 28", Request{Age: 28, AgeOp: AgeGreaterThanOrEqual}, with("dt-28", "lb-29"), 1},
		{"operator defaults to <", Request{Age: 28}, with("de-27"), 2},
		{"operator is case-insensitive", Request{Age: 28, AgeOp: " GTE "}, with("dt-28", "lb-29"), 1},
		{"max_age is <", Request{MaxAge: 29}, with("de-27", "dt-28"), 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.request.Limit = maxLimit
			chosen, err := validatedFilters(test.request)
			if err != nil {
				t.Fatal(err)
			}
			result := (Service{Now: func() time.Time { return savedNow }}).filter(filterList(), chosen, true)
			if got := trendPlayerIDs(result.Trends); !slices.Equal(got, test.want) || result.ExcludedByAge != test.wantExcluded {
				t.Fatalf("trends = %v (excluded %d), want %v (excluded %d)", got, result.ExcludedByAge, test.want, test.wantExcluded)
			}
		})
	}
}

func TestFilterComputesAgesOnTheDayRead(t *testing.T) {
	chosen, _ := validatedFilters(Request{Age: 28, AgeOp: AgeLessThan})
	dayBefore := time.Date(2027, time.May, 31, 23, 0, 0, 0, time.UTC)
	birthday := time.Date(2027, time.June, 1, 0, 30, 0, 0, time.UTC)
	before := (Service{Now: func() time.Time { return dayBefore }}).filter(filterList(), chosen, true)
	after := (Service{Now: func() time.Time { return birthday }}).filter(filterList(), chosen, true)
	if *before.Trends[0].Age != 27 || before.Trends[0].PlayerID != "de-27" {
		t.Fatalf("day before 28th birthday: %+v", before.Trends[0])
	}
	if after.Trends[0].PlayerID != "cb-unknown" {
		t.Fatalf("on the 28th birthday de-27 should fail < 28, got %v", trendPlayerIDs(after.Trends))
	}
	if after.Config.AgeAsOf != "2027-06-01" || after.Config.MaxAge != 28 || after.AgeFilter == nil || *after.AgeFilter != (AgeFilter{Age: 28, Op: "lt"}) {
		t.Fatalf("config = %+v, age filter = %+v", after.Config, after.AgeFilter)
	}
}

func TestFilterPositions(t *testing.T) {
	tests := []struct {
		name          string
		request       Request
		want          []string
		wantPositions []string
		wantMode      string
	}{
		{"no position filter", Request{}, []string{"de-27", "dt-28", "lb-29", "cb-unknown", "s-unknown"}, nil, ""},
		{"include", Request{Positions: []string{"cb", "DE", "CB"}}, []string{"de-27", "cb-unknown"}, []string{"DE", "CB"}, "include"},
		{"exclude", Request{Positions: []string{"CB", "S"}, PositionMode: "EXCLUDE"}, []string{"de-27", "dt-28", "lb-29"}, []string{"CB", "S"}, "exclude"},
		{"blank positions are no filter", Request{Positions: []string{" "}, PositionMode: "exclude"}, []string{"de-27", "dt-28", "lb-29", "cb-unknown", "s-unknown"}, nil, ""},
		{"exclude with a group", Request{Positions: []string{"DT"}, PositionMode: "exclude", PositionGroups: []string{"DL"}}, []string{"de-27"}, []string{"DT"}, "exclude"},
		{"limit counts filtered players", Request{Positions: []string{"LB"}, PositionMode: "exclude", Limit: 2}, []string{"de-27", "dt-28"}, []string{"LB"}, "exclude"},
		{"with an age filter", Request{Positions: []string{"DE", "LB"}, Age: 28, AgeOp: "gte"}, []string{"lb-29"}, []string{"DE", "LB"}, "include"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.request.Limit == 0 {
				test.request.Limit = maxLimit
			}
			chosen, err := validatedFilters(test.request)
			if err != nil {
				t.Fatal(err)
			}
			result := (Service{Now: func() time.Time { return savedNow }}).filter(filterList(), chosen, true)
			if got := trendPlayerIDs(result.Trends); !slices.Equal(got, test.want) {
				t.Fatalf("trends = %v, want %v", got, test.want)
			}
			if !slices.Equal(result.Positions, test.wantPositions) || result.PositionMode != test.wantMode {
				t.Fatalf("echo = %v %q, want %v %q", result.Positions, result.PositionMode, test.wantPositions, test.wantMode)
			}
		})
	}
}

func TestValidatedFiltersRejectsBadInput(t *testing.T) {
	tests := []struct {
		name    string
		request Request
		wantErr string
	}{
		{"age too high", Request{Age: 61}, "age must be between 0"},
		{"negative age", Request{Age: -1}, "age must be between 0"},
		{"unknown operator", Request{Age: 28, AgeOp: "eq"}, "age_op must be lt, lte, gt or gte"},
		{"operator without age", Request{AgeOp: "gt"}, "age_op needs an age"},
		{"max_age with age", Request{MaxAge: 28, Age: 26}, "use either max_age or age"},
		{"max_age with operator", Request{MaxAge: 28, AgeOp: "gt"}, "use either max_age or age"},
		{"group as a position", Request{Positions: []string{"DB"}}, `positions must be DE, DT, LB, CB or S, got "DB"`},
		{"unknown mode", Request{Positions: []string{"LB"}, PositionMode: "only"}, "position_mode must be include or exclude"},
		{"limit too high", Request{Limit: maxLimit + 1}, "limit must be between 1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := validatedFilters(test.request)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("err = %v, want %q", err, test.wantErr)
			}
		})
	}
}

type fakeSnapVersions struct {
	versions map[int]string
	err      error
}

func (f *fakeSnapVersions) SnapDatasetState(_ context.Context, season int) (history.SnapDatasetState, error) {
	if f.err != nil {
		return history.SnapDatasetState{}, f.err
	}
	return history.SnapDatasetState{Season: season, Version: f.versions[season]}, nil
}

func TestAnalyzeRebuildsWhenSnapDataChanged(t *testing.T) {
	versions := &fakeSnapVersions{versions: map[int]string{2025: "v1", 2026: "w1"}}
	lists := &fakeLists{}
	calls := 0
	service := savedService(lists, nil, &calls)
	service.SnapVersions = versions
	analyze := func() Result {
		t.Helper()
		result, err := service.Analyze(context.Background(), Request{Year: 2026, LeagueID: "79286"})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	analyze()
	var saved SavedList
	if err := json.Unmarshal(lists.lists["2026/79286/3"], &saved); err != nil {
		t.Fatal(err)
	}
	if want := map[int]string{2025: "v1", 2026: "w1"}; !maps.Equal(saved.SnapVersions, want) {
		t.Fatalf("saved versions = %v, want %v", saved.SnapVersions, want)
	}
	if !analyze().Saved || calls != 1 {
		t.Fatalf("unchanged versions should serve the saved list (MFL calls %d)", calls)
	}

	// A snap sync stored new 2025 data, and its own rebuild failed.
	versions.versions[2025] = "v2"
	if analyze().Saved || calls != 2 {
		t.Fatalf("changed versions should rebuild (MFL calls %d)", calls)
	}
	if !analyze().Saved || calls != 2 {
		t.Fatalf("the rebuilt list should be current again (MFL calls %d)", calls)
	}

	// A season synced for the first time also counts as a change.
	versions.versions[2024] = "u1"
	if analyze().Saved || calls != 3 {
		t.Fatalf("a newly synced season should rebuild (MFL calls %d)", calls)
	}

	// When the version check itself fails, the saved list is still served.
	versions.err = errors.New("throttled")
	if !analyze().Saved || calls != 3 {
		t.Fatalf("a failed version check should serve the saved list (MFL calls %d)", calls)
	}
}

func TestBuildFailsWhenSnapVersionsCannotBeRead(t *testing.T) {
	calls := 0
	service := savedService(&fakeLists{}, nil, &calls)
	service.SnapVersions = &fakeSnapVersions{err: errors.New("throttled")}
	if _, err := service.Rebuild(context.Background(), 2026, "79286"); err == nil || !strings.Contains(err.Error(), "read 2024 snap dataset version: throttled") {
		t.Fatalf("err = %v", err)
	}
}

func TestRebuildReportsAFailedSave(t *testing.T) {
	calls := 0
	lists := &fakeLists{putErr: errors.New("access denied"), lists: map[string][]byte{"2026/79286/3": {1}}}
	service := savedService(lists, nil, &calls)
	if _, err := service.Rebuild(context.Background(), 2026, "79286"); err == nil || !strings.Contains(err.Error(), "save 3-game free-agent trend list: access denied") {
		t.Fatalf("Rebuild err = %v", err)
	}
	rebuilt, err := service.RebuildForSnapSeason(context.Background(), 2026)
	if len(rebuilt) != 0 || err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("RebuildForSnapSeason = %v, %v; a failed save is not a rebuild", rebuilt, err)
	}
}

// sameJSON compares two values by their JSON encoding, which is how a saved
// list round-trips.
func sameJSON(t *testing.T, left, right any) bool {
	t.Helper()
	leftJSON, err := json.Marshal(left)
	if err != nil {
		t.Fatal(err)
	}
	rightJSON, err := json.Marshal(right)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(leftJSON, rightJSON)
}
