package dynamodbplayerstats

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
)

type fakeClient struct {
	mu         sync.Mutex
	queries    []*dynamodb.QueryInput
	writes     []types.WriteRequest
	state      map[string]types.AttributeValue
	queryItems []map[string]types.AttributeValue
}

func (f *fakeClient) BatchWriteItem(_ context.Context, input *dynamodb.BatchWriteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.BatchWriteItemOutput, error) {
	for _, requests := range input.RequestItems {
		f.writes = append(f.writes, requests...)
	}
	return &dynamodb.BatchWriteItemOutput{}, nil
}

func (f *fakeClient) GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	return &dynamodb.GetItemOutput{Item: f.state}, nil
}

func (f *fakeClient) PutItem(_ context.Context, input *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.state = input.Item
	return &dynamodb.PutItemOutput{}, nil
}

func (f *fakeClient) Query(_ context.Context, input *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, input)
	if input.IndexName != nil {
		return &dynamodb.QueryOutput{Items: []map[string]types.AttributeValue{
			{"pk": stringValue("PLAYER#stale"), "sk": stringValue("GAME#2025#01#old")},
		}}, nil
	}
	if f.queryItems != nil {
		return &dynamodb.QueryOutput{Items: f.queryItems}, nil
	}
	return &dynamodb.QueryOutput{Items: []map[string]types.AttributeValue{
		encode(history.PlayerGameSnaps{
			PlayerID: "player-1", GameID: "game-1", Season: 2025, Week: 1, PositionGroup: "LB",
			DefenseSnaps: 52, TeamDefenseSnaps: 63, DefenseSnapPct: 0.83, Source: "nflverse-pfr",
		}),
		encode(history.PlayerGameSnaps{
			PlayerID: "player-1", GameID: "game-2", Season: 2024, Week: 2, PositionGroup: "DB",
			DefenseSnaps: 40, TeamDefenseSnaps: 60, DefenseSnapPct: 0.67, Source: "nflverse-pfr",
		}),
	}}, nil
}

func TestRepositoryReplacesSeasonAndQueriesPlayerHistory(t *testing.T) {
	client := &fakeClient{}
	repository, err := New(client, "player-game-stats")
	if err != nil {
		t.Fatal(err)
	}
	record := history.PlayerGameSnaps{
		PlayerID: "player-1", GameID: "game-1", Season: 2025, Week: 1, PositionGroup: "LB",
		DefenseSnaps: 52, TeamDefenseSnaps: 63, DefenseSnapPct: 0.83, Source: "nflverse-pfr",
	}
	if err := repository.PutPlayerGameSnaps(context.Background(), []history.PlayerGameSnaps{record}); err != nil {
		t.Fatal(err)
	}
	if len(client.writes) != 2 || client.writes[0].PutRequest == nil || client.writes[1].DeleteRequest == nil {
		t.Fatalf("writes = %+v", client.writes)
	}
	got, err := repository.PlayerGameSnaps(context.Background(), history.SnapQuery{
		PlayerIDs: []player.ID{"player-1"}, Seasons: []int{2025}, PositionGroups: []string{"LB"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].GameID != "game-1" || got[0].DefenseSnapPct != 0.83 {
		t.Fatalf("records = %+v", got)
	}
	// The saved free-agent list stamps these facts with the consistently read
	// dataset version, so the facts must be read consistently too.
	for _, query := range client.queries {
		if query.IndexName == nil && !aws.ToBool(query.ConsistentRead) {
			t.Fatalf("snap fact query is not consistent: %+v", query)
		}
	}
}

func TestRepositoryStoresDatasetState(t *testing.T) {
	client := &fakeClient{}
	repository, _ := New(client, "player-game-stats")
	want := history.SnapDatasetState{
		Season: 2025, SourceVersion: "sha256:source", Version: "sha256:abc", RecordCount: 123,
		ImportedAt: time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC),
	}
	if err := repository.PutSnapDatasetState(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, err := repository.SnapDatasetState(context.Background(), 2025)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("state = %+v, want %+v", got, want)
	}
}

func TestRepositoryStoresAndReadsWeeklyPlayerStats(t *testing.T) {
	client := &fakeClient{}
	repository, _ := New(client, "player-game-stats")
	record := history.PlayerGameStats{
		PlayerID: "player-1", SourcePlayerID: "00-001", DisplayName: "A Player", Position: "LB", PositionGroup: "LB",
		Season: 2025, Week: 1, GameType: "REG", GameID: "game-1", Team: "PHI", Opponent: "DAL",
		Metrics: map[string]float64{"def_sacks": 1.5}, Attributes: map[string]string{"headshot_url": "https://example.test/a.png"},
		Source: "nflverse-player-stats",
	}
	if err := repository.PutPlayerGameStats(context.Background(), []history.PlayerGameStats{record}); err != nil {
		t.Fatal(err)
	}
	if len(client.writes) == 0 || client.writes[0].PutRequest == nil {
		t.Fatalf("writes = %+v", client.writes)
	}
	client.queries = nil
	client.queryItems = []map[string]types.AttributeValue{encodePlayerStats(record), encode(history.PlayerGameSnaps{
		PlayerID: "player-1", GameID: "game-1", Season: 2025, Week: 1, Source: "nflverse-pfr",
	})}
	got, err := repository.PlayerGameStats(context.Background(), history.PlayerStatsQuery{
		PlayerIDs: []player.ID{"player-1"}, Seasons: []int{2025},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Metrics["def_sacks"] != 1.5 || got[0].Attributes["headshot_url"] == "" {
		t.Fatalf("stats = %+v", got)
	}
}

func TestRepositoryStoresPlayerStatsDatasetState(t *testing.T) {
	client := &fakeClient{}
	repository, _ := New(client, "player-game-stats")
	want := history.PlayerStatsDatasetState{
		Season: 2025, SourceVersion: "sha256:source", Version: "sha256:normalized", RecordCount: 42,
		ImportedAt: time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC),
	}
	if err := repository.PutPlayerStatsDatasetState(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, err := repository.PlayerStatsDatasetState(context.Background(), 2025)
	if err != nil || got != want {
		t.Fatalf("state = %+v, err = %v", got, err)
	}
}

func TestRepositoryStoresAndReadsDepthCharts(t *testing.T) {
	client := &fakeClient{}
	repository, _ := New(client, "player-game-stats")
	record := history.DepthChartObservation{
		PlayerID: "player-1", SourcePlayerID: "00-001", SourceProvider: "gsis", PlayerName: "A Player",
		Season: 2026, ObservedAt: time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC),
		LastSeenAt: time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC), Team: "PHI",
		PositionGroupID: 16, PositionGroup: "Base 4-3 D", PositionID: 11,
		Position: "LDE", PositionName: "Left Defensive End", PositionSlot: 1, DepthRank: 1,
		Source: "nflverse-depth-charts",
	}
	if err := repository.PutDepthChartObservations(context.Background(), []history.DepthChartObservation{record}); err != nil {
		t.Fatal(err)
	}
	if len(client.writes) == 0 || client.writes[0].PutRequest == nil {
		t.Fatalf("writes = %+v", client.writes)
	}
	client.queries = nil
	client.queryItems = []map[string]types.AttributeValue{encodeDepthChart(record), encodePlayerStats(history.PlayerGameStats{
		PlayerID: "player-1", SourcePlayerID: "00-001", Season: 2026, Week: 1, GameID: "game-1", Source: "test",
	})}
	got, err := repository.DepthChartObservations(context.Background(), history.DepthChartQuery{
		PlayerIDs: []player.ID{"player-1"}, Seasons: []int{2026},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].DepthRank != 1 || got[0].Position != "LDE" || !got[0].LastSeenAt.Equal(record.LastSeenAt) {
		t.Fatalf("depth charts = %+v", got)
	}
}

func TestRepositoryStoresDepthChartDatasetState(t *testing.T) {
	client := &fakeClient{}
	repository, _ := New(client, "player-game-stats")
	want := history.DepthChartDatasetState{
		Season: 2026, SourceVersion: "sha256:source", Version: "sha256:normalized", RecordCount: 42,
		ImportedAt: time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC),
	}
	if err := repository.PutDepthChartDatasetState(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, err := repository.DepthChartDatasetState(context.Background(), 2026)
	if err != nil || got != want {
		t.Fatalf("state = %+v, err = %v", got, err)
	}
}

func TestRepositoryRejectsDuplicateSnapKeysBeforeIO(t *testing.T) {
	client := &fakeClient{}
	repository, _ := New(client, "player-game-stats")
	record := history.PlayerGameSnaps{PlayerID: "same-player", SourcePlayerID: "First00", GameID: "game-1", Season: 2025, Week: 1, Source: "nflverse-pfr"}
	records := []history.PlayerGameSnaps{record}
	for i := 0; i < 25; i++ {
		other := record
		other.PlayerID = player.ID(fmt.Sprintf("other-%d", i))
		records = append(records, other)
	}
	record.SourcePlayerID = "Other00"
	records = append(records, record)
	if err := repository.PutPlayerGameSnaps(context.Background(), records); err == nil || !strings.Contains(err.Error(), "same-player") || !strings.Contains(err.Error(), "game-1") {
		t.Fatalf("error = %v", err)
	}
	if len(client.queries) != 0 || len(client.writes) != 0 {
		t.Fatal("duplicate keys caused DynamoDB IO")
	}
}
