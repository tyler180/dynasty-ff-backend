// Package lambdaapp defines the AWS Lambda request boundary for persistence.
package lambdaapp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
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
	"github.com/tyler180/dynasty-ff-backend/internal/storage/leaguestore"
)

const (
	ActionHealth                      = "health"
	ActionPutSnapshot                 = "put_snapshot"
	ActionLatestSnapshot              = "latest_snapshot"
	ActionSnapshotAt                  = "snapshot_at"
	ActionPutPlayer                   = "put_player"
	ActionPutAlias                    = "put_alias"
	ActionGetPlayer                   = "get_player"
	ActionResolvePlayer               = "resolve_player"
	ActionPutIdentities               = "put_identities"
	ActionSyncIdentities              = "sync_identities"
	ActionStartMFLSync                = "start_mfl_sync"
	ActionSyncMFL                     = "sync_mfl"
	ActionSyncSnapCounts              = "sync_snap_counts"
	ActionGetSnapCounts               = "get_snap_counts"
	ActionSyncPlayerStats             = "sync_player_stats"
	ActionGetPlayerStats              = "get_player_stats"
	ActionSyncDepthCharts             = "sync_depth_charts"
	ActionGetDepthCharts              = "get_depth_charts"
	ActionTopDefensiveFreeAgentTrends = "top_defensive_free_agent_trends"
	ActionDefensiveRosterComparison   = "defensive_roster_comparison"
	ActionAnalyze                     = "analyze"
)

type Request struct {
	Action             string             `json:"action"`
	Snapshot           *league.Snapshot   `json:"snapshot,omitempty"`
	LeagueID           league.ID          `json:"league_id,omitempty"`
	FranchiseID        league.FranchiseID `json:"franchise_id,omitempty"`
	Season             int                `json:"season,omitempty"`
	ObservedAt         string             `json:"observed_at,omitempty"`
	Player             *player.Profile    `json:"player,omitempty"`
	Alias              *identity.Alias    `json:"alias,omitempty"`
	PlayerID           player.ID          `json:"player_id,omitempty"`
	ExternalID         *player.ExternalID `json:"external_id,omitempty"`
	Players            []player.Profile   `json:"players,omitempty"`
	Aliases            []identity.Alias   `json:"aliases,omitempty"`
	IncludeDraft       *bool              `json:"include_draft,omitempty"`
	LiveDraft          bool               `json:"live_draft,omitempty"`
	SkipFantasyPros    bool               `json:"skip_fantasypros,omitempty"`
	TimeoutSeconds     int                `json:"timeout_seconds,omitempty"`
	LeagueConfigPath   string             `json:"league_config_path,omitempty"`
	Workers            int                `json:"workers,omitempty"`
	CapReliefTarget    float64            `json:"cap_relief_target,omitempty"`
	ProjectionFallback string             `json:"projection_fallback,omitempty"`
	PlayerIDs          []player.ID        `json:"player_ids,omitempty"`
	Seasons            []int              `json:"seasons,omitempty"`
	PositionGroups     []string           `json:"position_groups,omitempty"`
	Limit              int                `json:"limit,omitempty"`
	// Games is the snap-share window for trends and the roster comparison
	// (3-8); zero uses the default.
	Games        int      `json:"games,omitempty"`
	MaxAge       int      `json:"max_age,omitempty"`
	Age          int      `json:"age,omitempty"`
	AgeOp        string   `json:"age_op,omitempty"`
	Positions    []string `json:"positions,omitempty"`
	PositionMode string   `json:"position_mode,omitempty"`
	// RecencyWeeks: nil uses the trends default, 0 turns the filter off.
	RecencyWeeks *int `json:"recency_weeks,omitempty"`
}

type Response struct {
	Action                   string                          `json:"action"`
	Status                   string                          `json:"status"`
	Snapshot                 *league.Snapshot                `json:"snapshot,omitempty"`
	Player                   *player.Profile                 `json:"player,omitempty"`
	Warnings                 []string                        `json:"warnings,omitempty"`
	SyncedAt                 *time.Time                      `json:"synced_at,omitempty"`
	StoredPlayers            int                             `json:"stored_players,omitempty"`
	StoredAliases            int                             `json:"stored_aliases,omitempty"`
	IdentitySync             *identitysync.Result            `json:"identity_sync,omitempty"`
	SnapCountSync            *snapcountsync.Result           `json:"snap_count_sync,omitempty"`
	SnapCounts               []history.PlayerGameSnaps       `json:"snap_counts,omitempty"`
	PlayerStatsSync          *playerstatsync.Result          `json:"player_stats_sync,omitempty"`
	PlayerStats              []history.PlayerGameStats       `json:"player_stats,omitempty"`
	DepthChartSync           *depthchartsync.Result          `json:"depth_chart_sync,omitempty"`
	DepthCharts              []history.DepthChartObservation `json:"depth_charts,omitempty"`
	DefensiveFreeAgentTrends *freeagenttrends.Result         `json:"defensive_free_agent_trends,omitempty"`
	DefensiveRoster          *rostercomparison.Result        `json:"defensive_roster,omitempty"`
	Analysis                 *snapshotanalysis.Result        `json:"analysis,omitempty"`
}

type Syncer interface {
	Sync(context.Context, mflingest.Request) (mflingest.Result, error)
}

type SyncStarter interface {
	Start(context.Context, Request) error
}

type IdentitySyncer interface {
	Sync(context.Context, identitysync.Request) (identitysync.Result, error)
}

type Analyzer interface {
	Analyze(context.Context, snapshotanalysis.Request) (snapshotanalysis.Result, error)
}

type SnapCountSyncer interface {
	Sync(context.Context, snapcountsync.Request) (snapcountsync.Result, error)
}

type PlayerStatsSyncer interface {
	Sync(context.Context, playerstatsync.Request) (playerstatsync.Result, error)
}

type DepthChartSyncer interface {
	Sync(context.Context, depthchartsync.Request) (depthchartsync.Result, error)
}

type FreeAgentTrendAnalyzer interface {
	Analyze(context.Context, freeagenttrends.Request) (freeagenttrends.Result, error)
	// Rebuild refreshes a league season's saved rising list after an MFL sync.
	Rebuild(ctx context.Context, leagueSeason int, leagueID string) (freeagenttrends.SavedList, error)
	// RebuildForSnapSeason refreshes the saved lists that use a snap season.
	RebuildForSnapSeason(ctx context.Context, snapSeason int) ([]string, error)
}

type RosterComparer interface {
	Compare(context.Context, rostercomparison.Request) (rostercomparison.Result, error)
}

type Handler struct {
	snapshots         leaguestore.Repository
	identities        identity.Repository
	syncer            Syncer
	syncStarter       SyncStarter
	identitySyncer    IdentitySyncer
	snapCountSyncer   SnapCountSyncer
	snapCounts        history.SnapReader
	playerStatsSyncer PlayerStatsSyncer
	playerStats       history.PlayerStatsReader
	depthChartSyncer  DepthChartSyncer
	depthCharts       history.DepthChartReader
	freeAgentTrends   FreeAgentTrendAnalyzer
	rosterComparison  RosterComparer
	analyzer          Analyzer
	now               func() time.Time
}

func (h *Handler) WithDepthCharts(syncer DepthChartSyncer, reader history.DepthChartReader) *Handler {
	h.depthChartSyncer = syncer
	h.depthCharts = reader
	return h
}

func (h *Handler) WithPlayerStats(syncer PlayerStatsSyncer, reader history.PlayerStatsReader) *Handler {
	h.playerStatsSyncer = syncer
	h.playerStats = reader
	return h
}

func (h *Handler) WithAnalyzer(analyzer Analyzer) *Handler {
	h.analyzer = analyzer
	return h
}

func (h *Handler) WithSyncer(syncer Syncer) *Handler {
	h.syncer = syncer
	return h
}

func (h *Handler) WithSyncStarter(starter SyncStarter) *Handler {
	h.syncStarter = starter
	return h
}

func (h *Handler) WithIdentitySyncer(syncer IdentitySyncer) *Handler {
	h.identitySyncer = syncer
	return h
}

func (h *Handler) WithSnapCounts(syncer SnapCountSyncer, reader history.SnapReader) *Handler {
	h.snapCountSyncer = syncer
	h.snapCounts = reader
	return h
}

func (h *Handler) WithFreeAgentTrends(analyzer FreeAgentTrendAnalyzer) *Handler {
	h.freeAgentTrends = analyzer
	return h
}

func (h *Handler) WithRosterComparison(comparer RosterComparer) *Handler {
	h.rosterComparison = comparer
	return h
}

func New(snapshots leaguestore.Repository, identities identity.Repository) (*Handler, error) {
	if snapshots == nil {
		return nil, fmt.Errorf("league snapshot repository is required")
	}
	if identities == nil {
		return nil, fmt.Errorf("player identity repository is required")
	}
	return &Handler{snapshots: snapshots, identities: identities}, nil
}

func (h *Handler) Handle(ctx context.Context, request Request) (Response, error) {
	action := strings.TrimSpace(request.Action)
	switch action {
	case ActionHealth:
		return Response{Action: action, Status: "ok"}, nil
	case ActionPutSnapshot:
		if request.Snapshot == nil {
			return Response{}, fmt.Errorf("snapshot is required")
		}
		if err := h.snapshots.PutSnapshot(ctx, *request.Snapshot); err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "stored"}, nil
	case ActionLatestSnapshot:
		snapshot, err := h.snapshots.LatestSnapshot(ctx, request.LeagueID, request.FranchiseID, request.Season)
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", Snapshot: &snapshot}, nil
	case ActionSnapshotAt:
		observedAt, err := time.Parse(time.RFC3339Nano, request.ObservedAt)
		if err != nil {
			return Response{}, fmt.Errorf("observed_at must be RFC3339: %w", err)
		}
		snapshot, err := h.snapshots.SnapshotAt(ctx, request.LeagueID, request.FranchiseID, request.Season, observedAt)
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", Snapshot: &snapshot}, nil
	case ActionPutPlayer:
		if request.Player == nil {
			return Response{}, fmt.Errorf("player is required")
		}
		if err := h.identities.PutPlayer(ctx, *request.Player); err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "stored"}, nil
	case ActionPutAlias:
		if request.Alias == nil {
			return Response{}, fmt.Errorf("alias is required")
		}
		if err := h.identities.PutAlias(ctx, *request.Alias); err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "stored"}, nil
	case ActionGetPlayer:
		profile, err := h.identities.GetPlayer(ctx, request.PlayerID)
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", Player: &profile}, nil
	case ActionResolvePlayer:
		if request.ExternalID == nil {
			return Response{}, fmt.Errorf("external_id is required")
		}
		profile, err := h.identities.ResolvePlayer(ctx, *request.ExternalID)
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", Player: &profile}, nil
	case ActionPutIdentities:
		if len(request.Players) == 0 && len(request.Aliases) == 0 {
			return Response{}, fmt.Errorf("players or aliases are required")
		}
		for _, profile := range request.Players {
			if err := h.identities.PutPlayer(ctx, profile); err != nil {
				return Response{}, err
			}
		}
		for _, alias := range request.Aliases {
			if err := h.identities.PutAlias(ctx, alias); err != nil {
				return Response{}, err
			}
		}
		return Response{
			Action: action, Status: "stored",
			StoredPlayers: len(request.Players), StoredAliases: len(request.Aliases),
		}, nil
	case ActionSyncIdentities:
		if h.identitySyncer == nil {
			return Response{}, fmt.Errorf("identity sync is not configured")
		}
		year := request.Season
		if year == 0 {
			year = time.Now().UTC().Year()
		}
		result, err := h.identitySyncer.Sync(ctx, identitysync.Request{Year: year, LeagueID: string(request.LeagueID), Workers: request.Workers})
		if err != nil {
			return Response{}, err
		}
		status := "stored"
		if !result.Complete {
			status = "partial"
		}
		return Response{Action: action, Status: status, IdentitySync: &result}, nil
	case ActionSyncMFL:
		if h.syncer == nil {
			return Response{}, fmt.Errorf("MFL sync is not configured")
		}
		timeout := time.Duration(request.TimeoutSeconds) * time.Second
		if timeout == 0 {
			timeout = 3 * time.Minute
		}
		includeDraft := true
		if request.IncludeDraft != nil {
			includeDraft = *request.IncludeDraft
		}
		result, err := h.syncer.Sync(ctx, mflingest.Request{
			Year: h.syncSeason(request.Season), LeagueID: string(request.LeagueID), FranchiseID: string(request.FranchiseID),
			LeagueConfigPath: request.LeagueConfigPath, IncludeDraft: includeDraft,
			LiveDraft: request.LiveDraft, SkipEvaluations: request.SkipFantasyPros, Timeout: timeout,
		})
		if err != nil {
			return Response{}, err
		}
		warnings := result.Warnings
		// The new snapshot makes the saved free-agent list out of date; a failed
		// rebuild leaves the next trends request to rebuild it instead.
		if h.freeAgentTrends != nil {
			snapshotLeague := result.Snapshot.League
			if _, err := h.freeAgentTrends.Rebuild(ctx, snapshotLeague.Season, string(snapshotLeague.ID)); err != nil {
				slog.WarnContext(ctx, "rebuild free-agent trend list after MFL sync", "error", err)
				warnings = append(warnings, "free-agent trend list not rebuilt: "+err.Error())
			}
		}
		return Response{
			Action: action, Status: "stored", Snapshot: &result.Snapshot,
			Warnings: warnings, SyncedAt: &result.SyncedAt,
		}, nil
	case ActionStartMFLSync:
		if h.syncStarter == nil {
			return Response{}, fmt.Errorf("asynchronous MFL sync is not configured")
		}
		includeDraft := true
		// A team refresh is the default: the full roster, cap, free-agent and
		// FantasyPros sync. LiveDraft selects the quick draft-day refresh, which
		// skips FantasyPros and requires rookie ADP.
		syncRequest := Request{
			Action: ActionSyncMFL, Season: request.Season, LeagueID: request.LeagueID, FranchiseID: request.FranchiseID,
			IncludeDraft: &includeDraft, TimeoutSeconds: 300,
		}
		if request.LiveDraft {
			syncRequest.LiveDraft = true
			syncRequest.SkipFantasyPros = true
			syncRequest.TimeoutSeconds = 120
		}
		if err := h.syncStarter.Start(ctx, syncRequest); err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "accepted"}, nil
	case ActionSyncSnapCounts:
		if h.snapCountSyncer == nil {
			return Response{}, fmt.Errorf("snap-count sync is not configured")
		}
		result, err := h.snapCountSyncer.Sync(ctx, snapcountsync.Request{Season: h.syncSeason(request.Season)})
		if err != nil {
			return Response{}, err
		}
		var warnings []string
		if h.freeAgentTrends != nil && !result.Unchanged {
			if _, err := h.freeAgentTrends.RebuildForSnapSeason(ctx, result.Season); err != nil {
				slog.WarnContext(ctx, "rebuild free-agent trend lists after snap-count sync", "error", err)
				warnings = append(warnings, "free-agent trend lists not rebuilt: "+err.Error())
			}
		}
		return Response{Action: action, Status: "stored", SnapCountSync: &result, Warnings: warnings}, nil
	case ActionGetSnapCounts:
		if h.snapCounts == nil {
			return Response{}, fmt.Errorf("snap-count repository is not configured")
		}
		seasons := request.Seasons
		if len(seasons) == 0 && request.Season != 0 {
			seasons = []int{request.Season}
		}
		records, err := h.snapCounts.PlayerGameSnaps(ctx, history.SnapQuery{
			PlayerIDs: request.PlayerIDs, Seasons: seasons, PositionGroups: request.PositionGroups,
		})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", SnapCounts: records}, nil
	case ActionSyncPlayerStats:
		if h.playerStatsSyncer == nil {
			return Response{}, fmt.Errorf("player-stat sync is not configured")
		}
		result, err := h.playerStatsSyncer.Sync(ctx, playerstatsync.Request{Season: h.syncSeason(request.Season)})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "stored", PlayerStatsSync: &result}, nil
	case ActionGetPlayerStats:
		if h.playerStats == nil {
			return Response{}, fmt.Errorf("player-stat repository is not configured")
		}
		seasons := request.Seasons
		if len(seasons) == 0 && request.Season != 0 {
			seasons = []int{request.Season}
		}
		records, err := h.playerStats.PlayerGameStats(ctx, history.PlayerStatsQuery{PlayerIDs: request.PlayerIDs, Seasons: seasons})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", PlayerStats: records}, nil
	case ActionSyncDepthCharts:
		if h.depthChartSyncer == nil {
			return Response{}, fmt.Errorf("depth-chart sync is not configured")
		}
		result, err := h.depthChartSyncer.Sync(ctx, depthchartsync.Request{Season: h.syncSeason(request.Season)})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "stored", DepthChartSync: &result}, nil
	case ActionGetDepthCharts:
		if h.depthCharts == nil {
			return Response{}, fmt.Errorf("depth-chart repository is not configured")
		}
		seasons := request.Seasons
		if len(seasons) == 0 && request.Season != 0 {
			seasons = []int{request.Season}
		}
		records, err := h.depthCharts.DepthChartObservations(ctx, history.DepthChartQuery{PlayerIDs: request.PlayerIDs, Seasons: seasons})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", DepthCharts: records}, nil
	case ActionDefensiveRosterComparison:
		if h.rosterComparison == nil {
			return Response{}, fmt.Errorf("defensive roster comparison is not configured")
		}
		result, err := h.rosterComparison.Compare(ctx, rostercomparison.Request{
			Season: request.Season, LeagueID: string(request.LeagueID), FranchiseID: string(request.FranchiseID),
			Games: request.Games,
		})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", DefensiveRoster: &result}, nil
	case ActionTopDefensiveFreeAgentTrends:
		if h.freeAgentTrends == nil {
			return Response{}, fmt.Errorf("defensive free-agent trend analysis is not configured")
		}
		result, err := h.freeAgentTrends.Analyze(ctx, freeagenttrends.Request{
			Year: request.Season, LeagueID: string(request.LeagueID), Seasons: request.Seasons, Limit: request.Limit,
			Games:  request.Games,
			MaxAge: request.MaxAge, Age: request.Age, AgeOp: request.AgeOp, RecencyWeeks: request.RecencyWeeks,
			PositionGroups: request.PositionGroups, Positions: request.Positions, PositionMode: request.PositionMode,
		})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", DefensiveFreeAgentTrends: &result}, nil
	case ActionAnalyze:
		if h.analyzer == nil {
			return Response{}, fmt.Errorf("analysis is not configured")
		}
		result, err := h.analyzer.Analyze(ctx, snapshotanalysis.Request{
			Year: request.Season, LeagueID: request.LeagueID, FranchiseID: request.FranchiseID,
			CapReliefTarget: request.CapReliefTarget, ProjectionFallback: request.ProjectionFallback,
		})
		if err != nil {
			return Response{}, err
		}
		return Response{Action: action, Status: "ok", Analysis: &result}, nil
	default:
		return Response{}, fmt.Errorf("unknown action %q", action)
	}
}
