// Package mflfreeagents reads the current defensive free-agent pool through
// the read-only MFL MCP server.
package mflfreeagents

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	mflsync "github.com/tyler180/dynasty-ff-backend/internal/provider/mfl"
)

type Credentials interface {
	Environment(context.Context) (map[string]string, error)
}

type Source struct {
	MCPCommand  string
	Credentials Credentials
}

func (s Source) DefensiveFreeAgents(ctx context.Context, year int, leagueID string) ([]mflsync.DefensiveFreeAgent, error) {
	client, err := s.connect(ctx, year, leagueID)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	var playersPayload, freeAgentsPayload map[string]any
	if err := client.Call(ctx, "get_players", map[string]any{"year": year, "details": true}, &playersPayload); err != nil {
		return nil, err
	}
	if err := client.Call(ctx, "get_free_agents", map[string]any{"year": year, "league_id": leagueID}, &freeAgentsPayload); err != nil {
		return nil, err
	}
	return mflsync.DefensiveFreeAgents(playersPayload, freeAgentsPayload), nil
}

// DefensiveSeasonScores returns league-scored points so far this season for
// every defensive player MFL has scored, free agent or rostered.
func (s Source) DefensiveSeasonScores(ctx context.Context, year int, leagueID string) ([]mflsync.SeasonScore, error) {
	client, err := s.connect(ctx, year, leagueID)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	var playersPayload, totalsPayload, averagesPayload map[string]any
	if err := client.Call(ctx, "get_players", map[string]any{"year": year}, &playersPayload); err != nil {
		return nil, err
	}
	scores := map[string]any{"year": year, "league_id": leagueID, "week": "YTD"}
	if err := client.Call(ctx, "get_player_scores", scores, &totalsPayload); err != nil {
		return nil, fmt.Errorf("load %d season-to-date MFL scores: %w", year, err)
	}
	scores["week"] = "AVG"
	if err := client.Call(ctx, "get_player_scores", scores, &averagesPayload); err != nil {
		return nil, fmt.Errorf("load %d per-game MFL scores: %w", year, err)
	}
	return mflsync.DefensiveSeasonScores(playersPayload, totalsPayload, averagesPayload), nil
}

func (s Source) connect(ctx context.Context, year int, leagueID string) (*mflsync.CommandClient, error) {
	if strings.TrimSpace(s.MCPCommand) == "" || s.Credentials == nil {
		return nil, fmt.Errorf("MFL MCP command and credentials are required")
	}
	environment, err := s.Credentials.Environment(ctx)
	if err != nil {
		return nil, err
	}
	if environment == nil {
		environment = map[string]string{}
	}
	environment["MFL_YEAR"] = strconv.Itoa(year)
	environment["MFL_LEAGUE_ID"] = leagueID
	return mflsync.ConnectCommandWithEnvironment(ctx, s.MCPCommand, environment)
}
