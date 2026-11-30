// Package freeagenttrends ranks current MFL defensive free agents by sustained
// increases in their defensive snap participation.
package freeagenttrends

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
	mflsync "github.com/tyler180/dynasty-ff-backend/internal/provider/mfl"
	"github.com/tyler180/dynasty-ff-models/usage"
)

const (
	defaultLimit = 10
	maxLimit     = 50
	queryBatch   = 100

	// MinGames through MaxGames are the snap-share windows a request may ask
	// for: the last N games compared with the N before them. Every one is
	// saved, so each loads from S3.
	MinGames     = 3
	MaxGames     = 8
	DefaultGames = 3

	// DefaultRecencyWeeks is how many of the most recent NFL regular-season
	// weeks a free agent's recent games must fall within at DefaultGames.
	DefaultRecencyWeeks = DefaultGames + recencySlackWeeks
	// recencySlackWeeks is how many weeks beyond N the last N games may span,
	// for byes and missed games.
	recencySlackWeeks = 3
	maxRecencyWeeks   = 18
)

// NormalizedGames returns the requested window, DefaultGames for zero, or an
// error outside MinGames through MaxGames.
func NormalizedGames(games int) (int, error) {
	if games == 0 {
		return DefaultGames, nil
	}
	if games < MinGames || games > MaxGames {
		return 0, fmt.Errorf("games must be between %d and %d", MinGames, MaxGames)
	}
	return games, nil
}

// UsageConfig is the usage model config for an N-game window: the last N
// games against the N before them, with a rise confirmed by two-thirds of the
// recent games, rounded up (2 of 3, 6 of 8).
func UsageConfig(games int) usage.Config {
	return usage.Config{BaselineGames: games, RecentGames: games, MinimumConfirmingGames: (2*games + 2) / 3}
}

// RecencyWeeksFor is the default recency window for an N-game window: the
// last N games must fall within the last N+3 NFL regular-season weeks.
func RecencyWeeksFor(games int) int {
	return games + recencySlackWeeks
}

type FreeAgentSource interface {
	DefensiveFreeAgents(context.Context, int, string) ([]mflsync.DefensiveFreeAgent, error)
}

// SeasonScoreSource reports league-scored points so far this season for every
// defensive player MFL has scored.
type SeasonScoreSource interface {
	DefensiveSeasonScores(context.Context, int, string) ([]mflsync.SeasonScore, error)
}

// ListStore keeps one saved rising list per league season and snap-share
// window, each as one JSON object.
type ListStore interface {
	// GetTrendList returns the saved list; ok is false when none is saved.
	GetTrendList(ctx context.Context, leagueSeason int, leagueID string, games int) (payload []byte, ok bool, err error)
	PutTrendList(ctx context.Context, leagueSeason int, leagueID string, games int, payload []byte) error
	// TrendListLeagues lists the leagues with a saved list for the season.
	TrendListLeagues(ctx context.Context, leagueSeason int) ([]string, error)
}

// SnapshotClock reports when the league's newest MFL snapshot was taken. A
// saved list built before it is out of date.
type SnapshotClock interface {
	LatestSnapshotTime(ctx context.Context, leagueSeason int, leagueID string) (observedAt time.Time, ok bool, err error)
}

// SnapVersionReader reports each snap season's stored dataset version, which
// changes whenever sync_snap_counts stores new data.
type SnapVersionReader interface {
	SnapDatasetState(context.Context, int) (history.SnapDatasetState, error)
}

// Age comparison operators for Request.AgeOp.
const (
	AgeLessThan           = "lt"
	AgeLessThanOrEqual    = "lte"
	AgeGreaterThan        = "gt"
	AgeGreaterThanOrEqual = "gte"
)

// Position filter modes for Request.PositionMode.
const (
	PositionInclude = "include"
	PositionExclude = "exclude"
)

// trendPositions are the MFL defensive positions the position filter accepts.
var trendPositions = []string{"DE", "DT", "LB", "CB", "S"}

type Request struct {
	Year     int
	LeagueID string
	Seasons  []int
	Limit    int
	// Games is the snap-share window, MinGames through MaxGames; zero is
	// DefaultGames.
	Games int
	// MaxAge, when positive, keeps only players younger than MaxAge today. It
	// is shorthand for Age: MaxAge, AgeOp: AgeLessThan.
	MaxAge int
	// Age and AgeOp keep players whose age today compares to Age as AgeOp
	// says (lt, lte, gt or gte; lt when empty). Zero Age is no age filter.
	// Players without a known birthdate are always kept, with an unknown age.
	Age   int
	AgeOp string
	// RecencyWeeks keeps only players whose last Games regular-season games
	// all fall within the most recent RecencyWeeks NFL regular-season weeks
	// played. Nil uses RecencyWeeksFor(Games); zero disables the filter.
	RecencyWeeks *int
	// PositionGroups keeps only players in these groups (DL, LB, DB). Empty
	// keeps all three.
	PositionGroups []string
	// Positions (DE, DT, LB, CB, S) are kept or removed as PositionMode says
	// (include or exclude; include when empty). Empty Positions keeps all.
	Positions    []string
	PositionMode string
}

// RecencyWindow is the oldest NFL regular-season week a player's recent games
// may fall in.
type RecencyWindow struct {
	Weeks      int `json:"weeks"`
	FromSeason int `json:"from_season"`
	FromWeek   int `json:"from_week"`
}

// AgeFilter is the age filter a result applied.
type AgeFilter struct {
	Age int    `json:"age"`
	Op  string `json:"op"`
}

type Result struct {
	LeagueID                  string   `json:"league_id"`
	LeagueSeason              int      `json:"league_season"`
	SnapSeasons               []int    `json:"snap_seasons"`
	AvailableDefensivePlayers int      `json:"available_defensive_players"`
	ResolvedPlayers           int      `json:"resolved_players"`
	PlayersWithSnapData       int      `json:"players_with_snap_data"`
	UnresolvedMFLPlayerIDs    []string `json:"unresolved_mfl_player_ids,omitempty"`
	// Games is the snap-share window the trends use.
	Games int `json:"games"`
	// ExcludedByAge counts rising players the age filter removed.
	ExcludedByAge int `json:"excluded_by_age"`
	// ExcludedByRecency counts players whose recent games fall outside the
	// window; they are left out of Trends whatever their signal.
	ExcludedByRecency int            `json:"excluded_by_recency"`
	RecencyWindow     *RecencyWindow `json:"recency_window,omitempty"`
	AgeFilter         *AgeFilter     `json:"age_filter,omitempty"`
	// PositionGroups echoes the requested groups; omitted when all are shown.
	PositionGroups []string `json:"position_groups,omitempty"`
	Positions      []string `json:"positions,omitempty"`
	PositionMode   string   `json:"position_mode,omitempty"`
	// ListBuiltAt is when the full rising list these trends were filtered
	// from was built; Saved is true when it came from the saved list.
	ListBuiltAt time.Time `json:"list_built_at"`
	Saved       bool      `json:"saved"`
	// PointsAvailable is false when the trends carry no season points.
	PointsAvailable bool         `json:"points_available"`
	Method          string       `json:"method"`
	Config          usage.Config `json:"config"`
	Trends          []Trend      `json:"trends"`
}

// Trend is the model's trend plus the player's Pro Football Reference and MFL
// IDs, which the frontend turns into links, and his fantasy points this
// season. Embedding keeps the JSON flat.
type Trend struct {
	usage.PlayerTrend
	// PFRPlayerID is the source player ID on the player's most recent snap
	// fact; empty when no fact carries one.
	PFRPlayerID string `json:"pfr_player_id,omitempty"`
	MFLPlayerID string `json:"mfl_player_id,omitempty"`
	// SeasonPoints is nil when MFL's scores could not be loaded; a player MFL
	// has not scored this season has zero points.
	SeasonPoints *SeasonPoints `json:"season_points,omitempty"`
}

// SeasonPoints is a player's league-scored fantasy points so far this season,
// as of the list's build.
type SeasonPoints struct {
	// MFLPlayerID is set in the saved list's league-wide table, where it links
	// a rostered player to MFL; trends carry it on the trend itself.
	MFLPlayerID   string  `json:"mfl_player_id,omitempty"`
	Points        float64 `json:"points"`
	Games         int     `json:"games"`
	PointsPerGame float64 `json:"points_per_game"`
}

// savedListVersion changes when SavedList's shape does; a saved list with
// another version is rebuilt rather than read.
const savedListVersion = 3

// SavedList is every rising, recently active defensive free agent for one
// league season and snap-share window, before any age, position or limit
// filter.
type SavedList struct {
	Version      int       `json:"version"`
	BuiltAt      time.Time `json:"built_at"`
	LeagueID     string    `json:"league_id"`
	LeagueSeason int       `json:"league_season"`
	Games        int       `json:"games"`
	SnapSeasons  []int     `json:"snap_seasons"`
	// SnapVersions is each snap season's dataset version, read before the
	// facts; a list whose versions no longer match the store is out of date.
	SnapVersions              map[int]string `json:"snap_versions,omitempty"`
	AvailableDefensivePlayers int            `json:"available_defensive_players"`
	ResolvedPlayers           int            `json:"resolved_players"`
	PlayersWithSnapData       int            `json:"players_with_snap_data"`
	UnresolvedMFLPlayerIDs    []string       `json:"unresolved_mfl_player_ids,omitempty"`
	ExcludedByRecency         int            `json:"excluded_by_recency"`
	RecencyWindow             *RecencyWindow `json:"recency_window,omitempty"`
	Method                    string         `json:"method"`
	Config                    usage.Config   `json:"config"`
	Trends                    []SavedTrend   `json:"trends"`
	// PointsAvailable is false when MFL's season scores could not be loaded.
	// SeasonPoints then is empty; otherwise it holds every defensive player
	// MFL has scored this season, keyed by canonical player ID, so rostered
	// players can be compared without another MFL call.
	PointsAvailable bool                       `json:"points_available"`
	SeasonPoints    map[player.ID]SeasonPoints `json:"season_points,omitempty"`
}

// SavedTrend keeps the birthdate so ages are computed on the day of reading.
type SavedTrend struct {
	Trend
	BirthDate string `json:"birth_date,omitempty"`
}

type Service struct {
	FreeAgents FreeAgentSource
	Identities identity.BulkResolver
	Snaps      history.SnapReader
	// Schedule supplies the NFL weeks played; required unless recency is off.
	Schedule history.ScheduleReader
	// Scores supplies season points; nil, or a failed load, leaves them out.
	Scores SeasonScoreSource
	// Lists saves the full rising list; nil builds it on every request.
	Lists ListStore
	// Snapshots and SnapVersions mark a saved list out of date when MFL or snap
	// data changed after it was built; nil skips that check.
	Snapshots    SnapshotClock
	SnapVersions SnapVersionReader
	// Now returns the current time; ages are computed on its UTC date. Nil uses time.Now.
	Now func() time.Time
}

// filters is a validated Request's filter set.
type filters struct {
	limit     int
	age       *AgeFilter
	groups    positionGroups
	positions map[string]struct{}
	mode      string
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s Service) Analyze(ctx context.Context, request Request) (Result, error) {
	if s.FreeAgents == nil || s.Identities == nil || s.Snaps == nil {
		return Result{}, fmt.Errorf("free-agent source, identity resolver, and snap repository are required")
	}
	if request.Year < 2000 || request.Year > 2100 || strings.TrimSpace(request.LeagueID) == "" {
		return Result{}, fmt.Errorf("league season and league ID are required")
	}
	seasons := normalizedSeasons(request.Year, request.Seasons)
	if len(seasons) == 0 || len(seasons) > 10 {
		return Result{}, fmt.Errorf("between one and ten snap seasons are required")
	}
	games, err := NormalizedGames(request.Games)
	if err != nil {
		return Result{}, err
	}
	recencyWeeks := RecencyWeeksFor(games)
	if request.RecencyWeeks != nil {
		recencyWeeks = *request.RecencyWeeks
	}
	if recencyWeeks < 0 || recencyWeeks > maxRecencyWeeks {
		return Result{}, fmt.Errorf("recency_weeks must be between 0 (no filter) and %d", maxRecencyWeeks)
	}
	if recencyWeeks > 0 && s.Schedule == nil {
		return Result{}, fmt.Errorf("an NFL schedule source is required for recency filtering")
	}
	chosen, err := validatedFilters(request)
	if err != nil {
		return Result{}, err
	}

	// Only the default seasons and each window's default recency are saved;
	// anything else is built for this request alone.
	if s.Lists == nil || recencyWeeks != RecencyWeeksFor(games) || !slices.Equal(seasons, normalizedSeasons(request.Year, nil)) {
		list, err := s.build(ctx, request.Year, request.LeagueID, seasons, games, recencyWeeks)
		if err != nil {
			return Result{}, err
		}
		return s.filter(list, chosen, false), nil
	}
	if list, ok := s.savedList(ctx, request.Year, request.LeagueID, games); ok {
		return s.filter(list, chosen, true), nil
	}
	// One missing or out-of-date window rebuilds them all: the data load is
	// the slow part and is shared.
	lists, err := s.buildAll(ctx, request.Year, request.LeagueID)
	if err != nil {
		return Result{}, err
	}
	// The request is answered from the fresh build even if saving fails.
	if err := s.saveAll(ctx, lists); err != nil {
		slog.WarnContext(ctx, "save free-agent trend lists", "league_season", request.Year, "league_id", request.LeagueID, "error", err)
	}
	return s.filter(lists[games-MinGames], chosen, false), nil
}

// Rebuild builds and saves a league season's rising list for every window,
// MinGames through MaxGames, and returns the DefaultGames list. A failed save
// is an error: that window's saved list is still the old one.
func (s Service) Rebuild(ctx context.Context, year int, leagueID string) (SavedList, error) {
	if s.FreeAgents == nil || s.Identities == nil || s.Snaps == nil || s.Schedule == nil {
		return SavedList{}, fmt.Errorf("free-agent source, identity resolver, snap repository, and NFL schedule are required")
	}
	lists, err := s.buildAll(ctx, year, leagueID)
	if err != nil {
		return SavedList{}, err
	}
	if err := s.saveAll(ctx, lists); err != nil {
		return SavedList{}, err
	}
	return lists[DefaultGames-MinGames], nil
}

// saveAll saves every list; one failure does not stop the others.
func (s Service) saveAll(ctx context.Context, lists []SavedList) error {
	if s.Lists == nil {
		return nil
	}
	var failures []error
	for _, list := range lists {
		payload, err := json.Marshal(list)
		if err != nil {
			failures = append(failures, fmt.Errorf("encode %d-game free-agent trend list: %w", list.Games, err))
			continue
		}
		if err := s.Lists.PutTrendList(ctx, list.LeagueSeason, list.LeagueID, list.Games, payload); err != nil {
			failures = append(failures, fmt.Errorf("save %d-game free-agent trend list: %w", list.Games, err))
		}
	}
	return errors.Join(failures...)
}

// RebuildForSnapSeason rebuilds every saved list whose default snap seasons
// include snapSeason: league seasons snapSeason through snapSeason+2. It
// returns the "season/league" lists rebuilt; one failure does not stop the
// others, and all failures are joined into the error.
func (s Service) RebuildForSnapSeason(ctx context.Context, snapSeason int) ([]string, error) {
	if s.Lists == nil {
		return nil, nil
	}
	var rebuilt []string
	var failures []error
	for year := snapSeason; year <= snapSeason+2; year++ {
		leagues, err := s.Lists.TrendListLeagues(ctx, year)
		if err != nil {
			failures = append(failures, fmt.Errorf("list saved %d free-agent trend lists: %w", year, err))
			continue
		}
		for _, leagueID := range leagues {
			if _, err := s.Rebuild(ctx, year, leagueID); err != nil {
				failures = append(failures, fmt.Errorf("rebuild %d/%s free-agent trend list: %w", year, leagueID, err))
				continue
			}
			rebuilt = append(rebuilt, fmt.Sprintf("%d/%s", year, leagueID))
		}
	}
	return rebuilt, errors.Join(failures...)
}

// SeasonPoints returns every scored defensive player's points this season,
// keyed by canonical player ID, from the saved list; it builds and saves the
// list when there is no current one. available is false when the list was
// built without MFL's scores.
func (s Service) SeasonPoints(ctx context.Context, year int, leagueID string) (points map[player.ID]SeasonPoints, available bool, err error) {
	if s.Lists != nil {
		if list, ok := s.savedList(ctx, year, leagueID, DefaultGames); ok {
			return list.SeasonPoints, list.PointsAvailable, nil
		}
	}
	list, err := s.Rebuild(ctx, year, leagueID)
	if err != nil {
		return nil, false, err
	}
	return list.SeasonPoints, list.PointsAvailable, nil
}

// savedList returns the saved list for a window when it exists, decodes, has
// the current version and is no older than the league's newest snapshot.
// Read problems are logged and treated as a missing list, so the caller
// rebuilds.
func (s Service) savedList(ctx context.Context, year int, leagueID string, games int) (SavedList, bool) {
	payload, ok, err := s.Lists.GetTrendList(ctx, year, leagueID, games)
	if err != nil {
		slog.WarnContext(ctx, "read saved free-agent trend list", "league_season", year, "league_id", leagueID, "error", err)
		return SavedList{}, false
	}
	if !ok {
		return SavedList{}, false
	}
	var list SavedList
	if err := json.Unmarshal(payload, &list); err != nil {
		slog.WarnContext(ctx, "decode saved free-agent trend list", "league_season", year, "league_id", leagueID, "error", err)
		return SavedList{}, false
	}
	if list.Version != savedListVersion || list.LeagueSeason != year || list.LeagueID != leagueID || list.Games != games {
		return SavedList{}, false
	}
	// When a freshness check itself fails, the list is still served: it is at
	// worst one sync behind, and the next request checks again.
	if s.Snapshots != nil {
		latest, ok, err := s.Snapshots.LatestSnapshotTime(ctx, year, leagueID)
		if err != nil {
			slog.WarnContext(ctx, "check latest league snapshot", "league_season", year, "league_id", leagueID, "error", err)
		} else if ok && list.BuiltAt.Before(latest) {
			return SavedList{}, false
		}
	}
	if s.SnapVersions != nil {
		current, err := s.snapVersions(ctx, list.SnapSeasons)
		if err != nil {
			slog.WarnContext(ctx, "check snap dataset versions", "league_season", year, "league_id", leagueID, "error", err)
		} else if !maps.Equal(current, list.SnapVersions) {
			return SavedList{}, false
		}
	}
	return list, true
}

// snapVersions reads each season's stored snap dataset version; seasons never
// synced are left out.
func (s Service) snapVersions(ctx context.Context, seasons []int) (map[int]string, error) {
	versions := make(map[int]string, len(seasons))
	for _, season := range seasons {
		state, err := s.SnapVersions.SnapDatasetState(ctx, season)
		if err != nil {
			return nil, fmt.Errorf("read %d snap dataset version: %w", season, err)
		}
		if state.Version != "" {
			versions[season] = state.Version
		}
	}
	return versions, nil
}

// pool is the data a rising list is built from, loaded once and shared by
// every window.
type pool struct {
	builtAt            time.Time
	year               int
	leagueID           string
	seasons            []int
	snapVersions       map[int]string
	available          int
	modelPlayers       []usage.Player
	birthDates, mflIDs map[player.ID]string
	unresolved         []string
	facts              []history.PlayerGameSnaps
	observations       []usage.Observation
	withSnaps          int
	pfrIDs             map[player.ID]string
	seasonPoints       map[player.ID]SeasonPoints
	pointsAvailable    bool
}

// build loads the data and builds one window's rising list.
func (s Service) build(ctx context.Context, year int, leagueID string, seasons []int, games, recencyWeeks int) (SavedList, error) {
	data, err := s.load(ctx, year, leagueID, seasons)
	if err != nil {
		return SavedList{}, err
	}
	return s.analyze(ctx, data, games, recencyWeeks)
}

// buildAll loads the data once and builds the default-seasons list for every
// window, MinGames through MaxGames, in that order.
func (s Service) buildAll(ctx context.Context, year int, leagueID string) ([]SavedList, error) {
	data, err := s.load(ctx, year, leagueID, normalizedSeasons(year, nil))
	if err != nil {
		return nil, err
	}
	lists := make([]SavedList, 0, MaxGames-MinGames+1)
	for games := MinGames; games <= MaxGames; games++ {
		list, err := s.analyze(ctx, data, games, RecencyWeeksFor(games))
		if err != nil {
			return nil, err
		}
		lists = append(lists, list)
	}
	return lists, nil
}

// load gathers MFL free agents, identities, snap facts and season points.
func (s Service) load(ctx context.Context, year int, leagueID string, seasons []int) (pool, error) {
	builtAt := s.now().UTC()
	// Versions are read before the facts, so data synced mid-build leaves the
	// list marked out of date rather than looking current.
	var snapVersions map[int]string
	if s.SnapVersions != nil {
		var err error
		if snapVersions, err = s.snapVersions(ctx, seasons); err != nil {
			return pool{}, err
		}
	}
	available, err := s.FreeAgents.DefensiveFreeAgents(ctx, year, leagueID)
	if err != nil {
		return pool{}, fmt.Errorf("load MFL defensive free agents: %w", err)
	}
	externalIDs := make([]player.ExternalID, 0, len(available))
	for _, candidate := range available {
		externalIDs = append(externalIDs, player.ExternalID{Provider: player.ProviderMFL, Value: candidate.MFLID})
	}
	profiles, err := s.Identities.ResolvePlayers(ctx, externalIDs)
	if err != nil {
		return pool{}, fmt.Errorf("resolve MFL defensive free agents: %w", err)
	}

	modelPlayers := make([]usage.Player, 0, len(profiles))
	playerIDs := make([]player.ID, 0, len(profiles))
	birthDates := make(map[player.ID]string)
	mflIDs := make(map[player.ID]string)
	unresolved := make([]string, 0)
	for _, candidate := range available {
		externalID := player.ExternalID{Provider: player.ProviderMFL, Value: candidate.MFLID}
		profile, ok := profiles[externalID]
		if !ok {
			unresolved = append(unresolved, candidate.MFLID)
			continue
		}
		modelPlayer := usage.Player{
			ID: string(profile.ID), Name: profile.DisplayName,
			Position: candidate.Position, PositionGroup: candidate.PositionGroup,
		}
		if profile.BirthDate != nil {
			modelPlayer.BirthdateUnix = profile.BirthDate.Unix()
			birthDates[profile.ID] = profile.BirthDate.UTC().Format(dateLayout)
		}
		modelPlayers = append(modelPlayers, modelPlayer)
		playerIDs = append(playerIDs, profile.ID)
		mflIDs[profile.ID] = candidate.MFLID
	}
	sort.Strings(unresolved)
	if len(modelPlayers) == 0 {
		return pool{}, fmt.Errorf("no MFL defensive free agents resolved to canonical players")
	}

	var facts []history.PlayerGameSnaps
	for start := 0; start < len(playerIDs); start += queryBatch {
		end := min(start+queryBatch, len(playerIDs))
		batch, err := s.Snaps.PlayerGameSnaps(ctx, history.SnapQuery{
			PlayerIDs: playerIDs[start:end], Seasons: seasons, PositionGroups: defensivePositionGroups,
		})
		if err != nil {
			return pool{}, fmt.Errorf("load defensive snap facts: %w", err)
		}
		facts = append(facts, batch...)
	}
	withSnaps := make(map[string]struct{})
	for _, fact := range facts {
		withSnaps[string(fact.PlayerID)] = struct{}{}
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
	seasonPoints, pointsAvailable := s.seasonPoints(ctx, year, leagueID)
	return pool{
		builtAt: builtAt, year: year, leagueID: leagueID, seasons: seasons, snapVersions: snapVersions,
		available: len(available), modelPlayers: modelPlayers, birthDates: birthDates, mflIDs: mflIDs,
		unresolved: unresolved, facts: facts, observations: observations, withSnaps: len(withSnaps),
		pfrIDs: LatestPFRPlayerIDs(facts), seasonPoints: seasonPoints, pointsAvailable: pointsAvailable,
	}, nil
}

// analyze runs the recency window and the usage model for one snap-share
// window over loaded data. It keeps every rising player.
func (s Service) analyze(ctx context.Context, data pool, games, recencyWeeks int) (SavedList, error) {
	// Recency filters the output, not the model input: the model always gets
	// the full pool, so its config and method are reported as usual.
	var window *RecencyWindow
	stale := map[player.ID]struct{}{}
	if recencyWeeks > 0 {
		var err error
		window, err = s.recencyWindow(ctx, data.year, recencyWeeks)
		if err != nil {
			return SavedList{}, err
		}
		stale = staleByRecency(data.facts, *window, games)
	}
	// Ages are left to the filter, which computes them on the day of reading;
	// the model's age filter is unused so every rising player is kept.
	report, err := usage.Analyze(usage.Input{Players: data.modelPlayers, Observations: data.observations, Config: UsageConfig(games)})
	if err != nil {
		return SavedList{}, fmt.Errorf("analyze defensive snap trends: %w", err)
	}
	rising := make([]SavedTrend, 0)
	for _, trend := range report.Trends {
		if trend.Signal != usage.SignalRising {
			continue
		}
		id := player.ID(trend.PlayerID)
		if _, ok := stale[id]; ok {
			continue
		}
		saved := SavedTrend{Trend: Trend{PlayerTrend: trend, PFRPlayerID: data.pfrIDs[id], MFLPlayerID: data.mflIDs[id]}, BirthDate: data.birthDates[id]}
		if data.pointsAvailable {
			points := data.seasonPoints[id] // zero when MFL has not scored him
			points.MFLPlayerID = ""
			saved.SeasonPoints = &points
		}
		rising = append(rising, saved)
	}
	return SavedList{
		Version: savedListVersion, BuiltAt: data.builtAt,
		LeagueID: data.leagueID, LeagueSeason: data.year, Games: games,
		SnapSeasons: data.seasons, SnapVersions: data.snapVersions,
		AvailableDefensivePlayers: data.available, ResolvedPlayers: len(data.modelPlayers),
		PlayersWithSnapData: data.withSnaps, UnresolvedMFLPlayerIDs: data.unresolved,
		ExcludedByRecency: len(stale), RecencyWindow: window,
		Method: report.Method, Config: report.Config, Trends: rising,
		PointsAvailable: data.pointsAvailable, SeasonPoints: data.seasonPoints,
	}, nil
}

// seasonPoints loads MFL's season scores and keys them by canonical player.
// Points are a supplement to the snap trends, so a failure is logged and the
// list is built without them.
func (s Service) seasonPoints(ctx context.Context, year int, leagueID string) (map[player.ID]SeasonPoints, bool) {
	if s.Scores == nil {
		return nil, false
	}
	scores, err := s.Scores.DefensiveSeasonScores(ctx, year, leagueID)
	if err != nil {
		slog.WarnContext(ctx, "load MFL season scores", "league_season", year, "league_id", leagueID, "error", err)
		return nil, false
	}
	externalIDs := make([]player.ExternalID, 0, len(scores))
	for _, score := range scores {
		externalIDs = append(externalIDs, player.ExternalID{Provider: player.ProviderMFL, Value: score.MFLID})
	}
	profiles, err := s.Identities.ResolvePlayers(ctx, externalIDs)
	if err != nil {
		slog.WarnContext(ctx, "resolve MFL season scores", "league_season", year, "league_id", leagueID, "error", err)
		return nil, false
	}
	points := make(map[player.ID]SeasonPoints, len(profiles))
	for _, score := range scores {
		profile, ok := profiles[player.ExternalID{Provider: player.ProviderMFL, Value: score.MFLID}]
		if !ok {
			continue
		}
		points[profile.ID] = SeasonPoints{
			MFLPlayerID: score.MFLID, Points: score.Points, Games: score.Games, PointsPerGame: score.PointsPerGame,
		}
	}
	return points, true
}

// filter applies the age, position and limit filters to a full list, in the
// list's ranked order. Ages are computed on today's UTC date.
func (s Service) filter(list SavedList, chosen filters, saved bool) Result {
	today := s.now().UTC()
	result := Result{
		LeagueID: list.LeagueID, LeagueSeason: list.LeagueSeason, SnapSeasons: list.SnapSeasons,
		AvailableDefensivePlayers: list.AvailableDefensivePlayers, ResolvedPlayers: list.ResolvedPlayers,
		PlayersWithSnapData: list.PlayersWithSnapData, UnresolvedMFLPlayerIDs: list.UnresolvedMFLPlayerIDs,
		Games:             list.Games,
		ExcludedByRecency: list.ExcludedByRecency, RecencyWindow: list.RecencyWindow,
		AgeFilter: chosen.age, PositionGroups: chosen.groups.list(),
		ListBuiltAt: list.BuiltAt, Saved: saved, PointsAvailable: list.PointsAvailable,
		Method: list.Method, Config: list.Config,
		Trends: make([]Trend, 0, chosen.limit),
	}
	result.Config.AgeAsOf = today.Format(dateLayout)
	if chosen.age != nil && chosen.age.Op == AgeLessThan {
		result.Config.MaxAge = chosen.age.Age // the model's own name for this filter
	}
	if len(chosen.positions) > 0 {
		result.Positions = orderedPositions(chosen.positions)
		result.PositionMode = chosen.mode
	}
	for _, saved := range list.Trends {
		trend := saved.Trend
		trend.Age = ageOn(saved.BirthDate, today)
		if !chosen.groups.includes(trend.PositionGroup) || !chosen.keepsPosition(trend.Position) {
			continue
		}
		if !chosen.keepsAge(trend.Age) {
			result.ExcludedByAge++
			continue
		}
		if len(result.Trends) < chosen.limit {
			result.Trends = append(result.Trends, trend)
		}
	}
	return result
}

func validatedFilters(request Request) (filters, error) {
	chosen := filters{limit: request.Limit}
	if chosen.limit == 0 {
		chosen.limit = defaultLimit
	}
	if chosen.limit < 1 || chosen.limit > maxLimit {
		return filters{}, fmt.Errorf("limit must be between 1 and %d", maxLimit)
	}
	if request.MaxAge < 0 || request.MaxAge > 60 {
		return filters{}, fmt.Errorf("max_age must be between 0 (no filter) and 60")
	}
	if request.Age < 0 || request.Age > 60 {
		return filters{}, fmt.Errorf("age must be between 0 (no filter) and 60")
	}
	age, op := request.Age, strings.ToLower(strings.TrimSpace(request.AgeOp))
	if request.MaxAge > 0 {
		if age > 0 || op != "" {
			return filters{}, fmt.Errorf("use either max_age or age with age_op, not both")
		}
		age, op = request.MaxAge, AgeLessThan
	}
	switch op {
	case "":
		op = AgeLessThan
	case AgeLessThan, AgeLessThanOrEqual, AgeGreaterThan, AgeGreaterThanOrEqual:
	default:
		return filters{}, fmt.Errorf("age_op must be lt, lte, gt or gte")
	}
	if age > 0 {
		chosen.age = &AgeFilter{Age: age, Op: op}
	} else if strings.TrimSpace(request.AgeOp) != "" {
		return filters{}, fmt.Errorf("age_op needs an age")
	}

	groups, err := normalizedPositionGroups(request.PositionGroups)
	if err != nil {
		return filters{}, err
	}
	chosen.groups = groups
	for _, value := range request.Positions {
		position := strings.ToUpper(strings.TrimSpace(value))
		if position == "" {
			continue
		}
		if !slices.Contains(trendPositions, position) {
			return filters{}, fmt.Errorf("positions must be DE, DT, LB, CB or S, got %q", value)
		}
		if chosen.positions == nil {
			chosen.positions = map[string]struct{}{}
		}
		chosen.positions[position] = struct{}{}
	}
	switch mode := strings.ToLower(strings.TrimSpace(request.PositionMode)); mode {
	case "", PositionInclude:
		chosen.mode = PositionInclude
	case PositionExclude:
		chosen.mode = PositionExclude
	default:
		return filters{}, fmt.Errorf("position_mode must be include or exclude")
	}
	return chosen, nil
}

// keepsAge applies the age filter. An unknown age always passes.
func (f filters) keepsAge(age *int) bool {
	if f.age == nil || age == nil {
		return true
	}
	switch f.age.Op {
	case AgeLessThanOrEqual:
		return *age <= f.age.Age
	case AgeGreaterThan:
		return *age > f.age.Age
	case AgeGreaterThanOrEqual:
		return *age >= f.age.Age
	default:
		return *age < f.age.Age
	}
}

func (f filters) keepsPosition(position string) bool {
	if len(f.positions) == 0 {
		return true
	}
	_, listed := f.positions[strings.ToUpper(strings.TrimSpace(position))]
	return listed == (f.mode == PositionInclude)
}

func orderedPositions(positions map[string]struct{}) []string {
	ordered := make([]string, 0, len(positions))
	for _, position := range trendPositions {
		if _, ok := positions[position]; ok {
			ordered = append(ordered, position)
		}
	}
	return ordered
}

const dateLayout = "2006-01-02"

// ageOn is the whole years from a YYYY-MM-DD birthdate to the given day, or
// nil when the birthdate is missing or unreadable.
func ageOn(birthDate string, day time.Time) *int {
	born, err := time.Parse(dateLayout, birthDate)
	if err != nil {
		return nil
	}
	age := day.Year() - born.Year()
	if day.Month() < born.Month() || (day.Month() == born.Month() && day.Day() < born.Day()) {
		age--
	}
	return &age
}

var defensivePositionGroups = []string{"DL", "LB", "DB"}

// positionGroups is the requested filter; nil means every defensive group.
type positionGroups map[string]struct{}

// normalizedPositionGroups upper-cases and de-duplicates the requested groups
// and rejects anything other than DL, LB and DB.
func normalizedPositionGroups(values []string) (positionGroups, error) {
	var groups positionGroups
	for _, value := range values {
		group := strings.ToUpper(strings.TrimSpace(value))
		if group == "" {
			continue
		}
		if group != "DL" && group != "LB" && group != "DB" {
			return nil, fmt.Errorf("position_groups must be DL, LB or DB, got %q", value)
		}
		if groups == nil {
			groups = positionGroups{}
		}
		groups[group] = struct{}{}
	}
	return groups, nil
}

func (g positionGroups) includes(group string) bool {
	if g == nil {
		return true
	}
	_, ok := g[strings.ToUpper(strings.TrimSpace(group))]
	return ok
}

// list returns the groups in DL, LB, DB order, or nil when unfiltered.
func (g positionGroups) list() []string {
	if g == nil {
		return nil
	}
	list := make([]string, 0, len(g))
	for _, group := range defensivePositionGroups {
		if _, ok := g[group]; ok {
			list = append(list, group)
		}
	}
	return list
}

// LatestPFRPlayerIDs maps each player to the PFR ID on his most recent snap
// fact, so an identity alias change resolves to the current ID. The roster
// comparison uses it too.
func LatestPFRPlayerIDs(facts []history.PlayerGameSnaps) map[player.ID]string {
	latest := make(map[player.ID]seasonWeek)
	ids := make(map[player.ID]string)
	for _, fact := range facts {
		id := strings.TrimSpace(fact.SourcePlayerID)
		if id == "" {
			continue
		}
		at := seasonWeek{fact.Season, fact.Week}
		if previous, ok := latest[fact.PlayerID]; ok && at.before(previous) {
			continue
		}
		latest[fact.PlayerID] = at
		ids[fact.PlayerID] = id
	}
	return ids
}

type seasonWeek struct{ season, week int }

func (w seasonWeek) before(other seasonWeek) bool {
	return w.season < other.season || (w.season == other.season && w.week < other.week)
}

// recencyWindow finds the oldest of the most recent `weeks` NFL
// regular-season weeks played, across the league season and the one before.
func (s Service) recencyWindow(ctx context.Context, year, weeks int) (*RecencyWindow, error) {
	games, err := s.Schedule.SeasonSchedules(ctx, []int{year - 1, year})
	if err != nil {
		return nil, fmt.Errorf("load NFL schedule: %w", err)
	}
	played := make(map[seasonWeek]struct{})
	for _, game := range games {
		if game.IsRegularSeason() {
			played[seasonWeek{game.Season, game.Week}] = struct{}{}
		}
	}
	if len(played) == 0 {
		return nil, fmt.Errorf("no NFL regular-season games stored for %d-%d; run sync_snap_counts for those seasons", year-1, year)
	}
	ordered := make([]seasonWeek, 0, len(played))
	for week := range played {
		ordered = append(ordered, week)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[j].before(ordered[i]) })
	oldest := ordered[min(weeks, len(ordered))-1]
	return &RecencyWindow{Weeks: weeks, FromSeason: oldest.season, FromWeek: oldest.week}, nil
}

// staleByRecency returns players whose last `games` regular-season games are
// not all within the window. Players with no regular-season games are left
// for the model, which reports them as lacking data.
func staleByRecency(facts []history.PlayerGameSnaps, window RecencyWindow, games int) map[player.ID]struct{} {
	byPlayer := make(map[player.ID][]seasonWeek)
	for _, fact := range facts {
		if history.IsRegularSeasonGameType(fact.GameType) {
			byPlayer[fact.PlayerID] = append(byPlayer[fact.PlayerID], seasonWeek{fact.Season, fact.Week})
		}
	}
	from := seasonWeek{window.FromSeason, window.FromWeek}
	stale := make(map[player.ID]struct{})
	for id, played := range byPlayer {
		sort.Slice(played, func(i, j int) bool { return played[j].before(played[i]) })
		for _, game := range played[:min(games, len(played))] {
			if game.before(from) {
				stale[id] = struct{}{}
				break
			}
		}
	}
	return stale
}

func normalizedSeasons(year int, seasons []int) []int {
	if len(seasons) == 0 {
		// Include the league season itself so the most recent games are used; the
		// model windows span season boundaries early in a season.
		return []int{year - 2, year - 1, year}
	}
	unique := make(map[int]struct{}, len(seasons))
	for _, season := range seasons {
		if season < 2012 || season > 2100 {
			return nil
		}
		unique[season] = struct{}{}
	}
	result := make([]int, 0, len(unique))
	for season := range unique {
		result = append(result, season)
	}
	sort.Ints(result)
	return result
}
