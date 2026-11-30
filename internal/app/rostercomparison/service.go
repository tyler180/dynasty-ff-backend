// Package rostercomparison reports a franchise's rostered defensive players
// with the same snap-share trend and season points the free-agent trends
// carry, so a rising free agent can be compared with the players he would
// replace.
package rostercomparison

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/tyler180/dynasty-ff-backend/internal/app/freeagenttrends"
	"github.com/tyler180/dynasty-ff-backend/internal/domain/league"
	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
	"github.com/tyler180/dynasty-ff-models/usage"
)

type SnapshotReader interface {
	LatestSnapshot(context.Context, league.ID, league.FranchiseID, int) (league.Snapshot, error)
}

type PlayerReader interface {
	GetPlayer(context.Context, player.ID) (player.Profile, error)
}

// PointsSource supplies season points by canonical player ID; the free-agent
// trends service reads them from its saved list.
type PointsSource interface {
	SeasonPoints(ctx context.Context, year int, leagueID string) (map[player.ID]freeagenttrends.SeasonPoints, bool, error)
}

type Request struct {
	Season      int
	LeagueID    string
	FranchiseID string
	// Games is the snap-share window, as for free-agent trends; zero is the
	// default.
	Games int
}

// Player is one rostered defender: the usage model's trend, whatever its
// signal, plus roster status, links and season points.
type Player struct {
	usage.PlayerTrend
	Status      string `json:"status"`
	NFLTeam     string `json:"nfl_team,omitempty"`
	PFRPlayerID string `json:"pfr_player_id,omitempty"`
	// MFLPlayerID comes from MFL's season scores, so it is empty for a player
	// MFL has not scored this season.
	MFLPlayerID string `json:"mfl_player_id,omitempty"`
	// SeasonPoints is nil when points are unavailable and zero for a player
	// MFL has not scored this season.
	SeasonPoints *freeagenttrends.SeasonPoints `json:"season_points,omitempty"`
}

type Result struct {
	LeagueID           string       `json:"league_id"`
	LeagueSeason       int          `json:"league_season"`
	FranchiseID        string       `json:"franchise_id"`
	SnapshotObservedAt time.Time    `json:"snapshot_observed_at"`
	SnapSeasons        []int        `json:"snap_seasons"`
	Games              int          `json:"games"`
	PointsAvailable    bool         `json:"points_available"`
	Method             string       `json:"method"`
	Config             usage.Config `json:"config"`
	Players            []Player     `json:"players"`
}

type Service struct {
	Snapshots SnapshotReader
	Players   PlayerReader
	Snaps     history.SnapReader
	// Points, when nil or failing, leaves season points out.
	Points PointsSource
	// Now returns the current time; ages are computed on its UTC date. Nil uses time.Now.
	Now func() time.Time
}

// defensiveGroups maps MFL roster positions to the snap feed's groups, as the
// free-agent pool does.
var defensiveGroups = map[string]string{
	"DE": "DL", "DT": "DL", "NT": "DL", "DL": "DL", "EDGE": "DL",
	"LB": "LB", "ILB": "LB", "OLB": "LB", "MLB": "LB",
	"CB": "DB", "DB": "DB", "S": "DB", "FS": "DB", "SS": "DB", "SAF": "DB",
}

// firstSnapSeason is the first season the snap-count feed covers.
const firstSnapSeason = 2012

var groupOrder = map[string]int{"DL": 0, "LB": 1, "DB": 2}

func (s Service) Compare(ctx context.Context, request Request) (Result, error) {
	if s.Snapshots == nil || s.Players == nil || s.Snaps == nil {
		return Result{}, fmt.Errorf("snapshot, player and snap repositories are required")
	}
	if request.Season < firstSnapSeason || request.Season > 2100 {
		return Result{}, fmt.Errorf("season must be between %d and 2100", firstSnapSeason)
	}
	leagueID, franchiseID := strings.TrimSpace(request.LeagueID), strings.TrimSpace(request.FranchiseID)
	if leagueID == "" || franchiseID == "" {
		return Result{}, fmt.Errorf("league and franchise IDs are required")
	}
	games, err := freeagenttrends.NormalizedGames(request.Games)
	if err != nil {
		return Result{}, err
	}
	snapshot, err := s.Snapshots.LatestSnapshot(ctx, league.ID(leagueID), league.FranchiseID(franchiseID), request.Season)
	if err != nil {
		return Result{}, fmt.Errorf("load latest league snapshot: %w", err)
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	// The league season and the two before it, as for free agents, but never
	// before the snap feed begins.
	seasons := make([]int, 0, 3)
	for season := max(request.Season-2, firstSnapSeason); season <= request.Season; season++ {
		seasons = append(seasons, season)
	}
	result := Result{
		LeagueID: leagueID, LeagueSeason: request.Season, FranchiseID: franchiseID,
		SnapshotObservedAt: snapshot.ObservedAt, SnapSeasons: seasons, Games: games, Players: []Player{},
	}

	assignments := make(map[player.ID]league.RosterAssignment)
	modelPlayers := make([]usage.Player, 0)
	playerIDs := make([]player.ID, 0)
	for _, assignment := range snapshot.Roster {
		position := strings.ToUpper(strings.TrimSpace(assignment.Position))
		group, defensive := defensiveGroups[position]
		if !defensive {
			continue
		}
		if _, seen := assignments[assignment.PlayerID]; seen {
			continue
		}
		profile, err := s.Players.GetPlayer(ctx, assignment.PlayerID)
		if err != nil {
			return Result{}, fmt.Errorf("load rostered player %s: %w", assignment.PlayerID, err)
		}
		modelPlayer := usage.Player{ID: string(profile.ID), Name: profile.DisplayName, Position: position, PositionGroup: group}
		if profile.BirthDate != nil {
			modelPlayer.BirthdateUnix = profile.BirthDate.Unix()
		}
		assignments[assignment.PlayerID] = assignment
		modelPlayers = append(modelPlayers, modelPlayer)
		playerIDs = append(playerIDs, assignment.PlayerID)
	}

	var facts []history.PlayerGameSnaps
	if len(playerIDs) > 0 {
		facts, err = s.Snaps.PlayerGameSnaps(ctx, history.SnapQuery{
			PlayerIDs: playerIDs, Seasons: seasons, PositionGroups: []string{"DL", "LB", "DB"},
		})
		if err != nil {
			return Result{}, fmt.Errorf("load rostered players' snap facts: %w", err)
		}
	}
	observations := make([]usage.Observation, 0, len(facts))
	for _, fact := range facts {
		observations = append(observations, usage.Observation{
			PlayerID: string(fact.PlayerID), GameID: fact.GameID, Season: fact.Season, Week: fact.Week,
			GameType: fact.GameType, PositionGroup: fact.PositionGroup,
			DefenseSnaps: fact.DefenseSnaps, TeamDefenseSnaps: fact.TeamDefenseSnaps,
			DefenseSnapPct: fact.DefenseSnapPct,
		})
	}
	if len(modelPlayers) == 0 {
		return result, nil
	}
	// The same windows as the free-agent trends, so the two compare directly.
	config := freeagenttrends.UsageConfig(games)
	config.AgeAsOf = now().UTC().Format("2006-01-02")
	report, err := usage.Analyze(usage.Input{Players: modelPlayers, Observations: observations, Config: config})
	if err != nil {
		return Result{}, fmt.Errorf("analyze rostered players' snap trends: %w", err)
	}
	result.Method, result.Config = report.Method, report.Config

	var points map[player.ID]freeagenttrends.SeasonPoints
	if s.Points != nil {
		points, result.PointsAvailable, err = s.Points.SeasonPoints(ctx, request.Season, leagueID)
		if err != nil {
			slog.WarnContext(ctx, "load season points for roster comparison", "league_season", request.Season, "league_id", leagueID, "error", err)
			points, result.PointsAvailable = nil, false
		}
	}
	pfrIDs := freeagenttrends.LatestPFRPlayerIDs(facts)
	for _, trend := range report.Trends {
		id := player.ID(trend.PlayerID)
		assignment := assignments[id]
		rostered := Player{
			PlayerTrend: trend, Status: string(assignment.Status), NFLTeam: assignment.NFLTeam, PFRPlayerID: pfrIDs[id],
		}
		if result.PointsAvailable {
			scored := points[id] // zero when MFL has not scored him
			rostered.MFLPlayerID, scored.MFLPlayerID = scored.MFLPlayerID, ""
			rostered.SeasonPoints = &scored
		}
		result.Players = append(result.Players, rostered)
	}
	sort.SliceStable(result.Players, func(i, j int) bool {
		left, right := result.Players[i], result.Players[j]
		if groupOrder[left.PositionGroup] != groupOrder[right.PositionGroup] {
			return groupOrder[left.PositionGroup] < groupOrder[right.PositionGroup]
		}
		if left.Position != right.Position {
			return left.Position < right.Position
		}
		return left.Name < right.Name
	})
	return result, nil
}
