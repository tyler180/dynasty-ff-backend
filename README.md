# Dynasty Football Backend

The application and data-integration layer for dynasty-football analysis. This
repository owns provider ingestion, canonical player identity, persistence,
league snapshots, model-input assembly, and deployment infrastructure. Pure
analysis remains in `dynasty-ff-models` and is consumed through its public
`analysis` and `draft` packages.

## Repository boundary

- `cmd/analyze`: local analysis and optimizer CLI
- `cmd/ingest-mfl`: read-only MFL snapshot ingestion
- `cmd/lambda`: AWS Lambda persistence handler
- `internal/provider/mfl`: MFL MCP adapter and normalization
- `internal/app/snapshotanalysis`: stored-fact adapter for the public analysis API
- `internal/app/snapcountsync`: PFR/nflverse defensive snap-count ingestion
- `internal/app/playerstatsync`: comprehensive nflverse weekly player-stat ingestion
- `internal/app/depthchartsync`: canonical nflverse depth-chart history ingestion
- `internal/identity`: canonical player identity contracts
- `internal/storage`: persistence adapters
- `internal/draftadapter`: conversion into the model's public input API
- `terraform`: backend deployment resources

## Deployment

See [docs/deployment.md](docs/deployment.md) for how merges deploy.

## Local development

Go 1.26 or newer is expected. For simultaneous local changes across both
repositories, use a temporary Go workspace containing the sibling checkouts.

```sh
make test
make build
```

Docker needs the parent directory as its build context because the image
builds against sibling checkouts of `dynasty-ff-models` and `mfl/mfl-mcp`
(the same layout CI uses). From this repository, run:

```sh
make docker-build
```

The equivalent direct command is:

```sh
docker build --platform linux/amd64 -f Dockerfile -t dynasty-ff-backend:local ..
```

Analyze the verified local league snapshot:

```sh
go run ./cmd/analyze -source data/team-mclean-2026-source.json
```

For a live refresh, build the read-only `mfl-mcp` server and provide its path
and league identity through environment variables:

```sh
export MFL_MCP_COMMAND='/path/to/mfl-mcp'
export MFL_YEAR=2026
export MFL_LEAGUE_ID=79286
export MFL_FRANCHISE_ID=0005
go run ./cmd/analyze -refresh-mfl
```

Credentials stay in the environment inherited by the MCP subprocess. Do not
put MFL credentials in command arguments, source files, or Terraform values.

## Lambda persistence API

The Lambda reads `PLAYER_IDENTITY_TABLE`, `PLAYER_GAME_STATS_TABLE`, and
`LEAGUE_DATA_BUCKET` from its environment. Terraform supplies all three values
from the resources it manages.
Invoke it with an explicit action. For example, the health check is:

```json
{"action":"health"}
```

## Authenticated HTTP API

Terraform provisions an API Gateway HTTP API in front of the same Lambda. Its
JWT authorizer accepts tokens only from the configured HTTPS issuer and audience.
Set these values for your OIDC provider when planning or applying:

```hcl
api_jwt_issuer    = "https://auth.k8s.749rmw.com/application/o/dynasty-ff/"
api_jwt_audiences = ["dynasty-ff-frontend"]
api_allowed_origins = [
  "https://dynasty-ff.k8s.749rmw.com",
  "http://localhost:3000",
]
```

Create an Authentik OAuth2/OpenID provider and application for `dynasty-ff`
before applying. The issuer must exactly match the token's `iss` claim,
including Authentik's trailing slash. Use that provider's client ID as the API
audience. The provider's redirect URI belongs to the self-hosted frontend; no
OIDC client secret is stored in this backend or sent to a browser.

Configure these strict redirect URIs on the public Authentik client before
wiring frontend sign-in:

```text
https://dynasty-ff.k8s.749rmw.com/auth/callback
http://localhost:3000/auth/callback
```

The HTTP boundary exposes only explicit application workflows. It does not expose
a generic action route, identity writes, arbitrary snapshot writes, or identity
sync. API Gateway validates the bearer token before these routes reach Lambda:

- `POST /v1/analyze`
- `POST /v1/snapshots/sync`
- `GET /v1/snapshots/latest`
- `GET /v1/snapshots/at`

`GET /health` is public for load-balancer and uptime probes and returns no league
data. The analyze request body is the direct action payload without an `action`
field:

```json
{
  "season": 2026,
  "league_id": "79286",
  "franchise_id": "0005",
  "projection_fallback": "auto",
  "cap_relief_target": 10
}
```

Call it with an OIDC access token:

```sh
curl --fail-with-body \
  --request POST "$DYNASTY_API_URL/v1/analyze" \
  --header "Authorization: Bearer $DYNASTY_ACCESS_TOKEN" \
  --header "Content-Type: application/json" \
  --data '{"season":2026,"league_id":"79286","franchise_id":"0005","projection_fallback":"auto","cap_relief_target":10}'
```

API errors intentionally omit internal storage and provider details. API Gateway
access logs contain request metadata but not bearer tokens or request bodies.

`POST /v1/snapshots/sync` queues an asynchronous Lambda invocation and returns
`202 Accepted`, avoiding API Gateway's synchronous integration timeout. The body
holds the league coordinates and an optional `mode`:

- `team` (the default): the full refresh of roster, salaries, free agents, draft
  picks and FantasyPros values. A missing provider, such as FantasyPros or rookie
  ADP, becomes a warning on the snapshot instead of failing it.
- `draft`: the quick draft-day refresh. It adds live draft results, skips
  FantasyPros so a slow provider cannot block a pick, and refuses to store a
  snapshot when no available rookie has ADP. It overlays the fresh roster, picks,
  availability and rookie ADP onto the newest snapshot containing historical
  points and replacement levels, so durable analysis inputs are kept.

Any other `mode` returns `400`. Poll `/v1/snapshots/latest` until `observed_at`
changes, then call `/v1/analyze`.

Normalized league snapshots support `put_snapshot`, `latest_snapshot`, and
`snapshot_at`. Snapshot objects are immutable and stored below:

```text
snapshots/<season>/<league-id>/<franchise-id>/<UTC timestamp>.json
```

Canonical identity bootstrap and lookup support `put_player`, `put_alias`,
`put_identities`, `get_player`, and `resolve_player`. `put_identities` accepts
`players` and `aliases` arrays for crosswalk bootstrap, writing all profiles
before their aliases. A player profile must be written before an alias that
points to it. Example requests:

```json
{
  "action": "put_player",
  "player": {"id": "canonical-player-id", "display_name": "Player Name"}
}
```

Normal operation uses `sync_identities`, not manual batches. It fetches the
current league's rostered and free-agent MFL IDs through the bundled read-only
MCP server, joins those IDs to the weekly DynastyProcess provider crosswalk,
and idempotently writes canonical profiles and provider aliases:

```json
{
  "action": "sync_identities",
  "season": 2026,
  "league_id": "79286"
}
```

The importer uses batch-consistent reads to preserve existing identities and
manual mappings. New canonical IDs are deterministic opaque UUIDs rather than
MFL, GSIS, or other provider IDs. When the source assigns one provider alias to
multiple MFL players, that alias is omitted and listed in `ambiguous_aliases`;
the remaining identities continue importing. Conflicts with an existing,
unambiguous mapping still stop the run for review and are never silently
replaced. The response reports source, MFL, eligible, unmatched, existing,
created, profile-write, and alias-write counts. MFL IDs missing from both the
crosswalk and DynamoDB are returned for manual review.

The Lambda timeout is 15 minutes. The importer reserves 20 seconds before its
deadline, stops scheduling new DynamoDB writes, and returns `status: "partial"`
with `identity_sync.complete: false` if more work remains. Invoke the identical
`sync_identities` request again to continue. Existing aliases are skipped and
new canonical IDs are deterministic, so retries are safe. A normal completed
response has `status: "stored"` and `identity_sync.complete: true`.

The crosswalk is fetched at runtime from the public
[DynastyProcess data repository](https://github.com/DynastyProcess/data), which
is updated weekly and licensed GPL-3.0. Override `IDENTITY_SOURCE_URL` only for
a controlled mirror or test fixture.

```json
{
  "action": "put_alias",
  "alias": {
    "external_id": {"provider": "mfl", "value": "15751"},
    "player_id": "canonical-player-id",
    "source": "manual-bootstrap",
    "resolution_method": "manual",
    "manual_override": true,
    "ingested_at": "2026-08-13T00:00:00Z"
  }
}
```

After `sync_identities` completes, `sync_mfl` runs the bundled
read-only `mfl-mcp`, resolves every roster player through the identity table,
and writes the normalized snapshot to S3:

```json
{
  "action": "sync_mfl",
  "season": 2026,
  "league_id": "79286",
  "franchise_id": "0005",
  "include_draft": true,
  "skip_fantasypros": true
}
```

Set `skip_fantasypros` to `true` for a zero-call fallback when FantasyPros is
unavailable or rate limited. The stored snapshot will use MFL rosters, draft
state, league-scored history, rookie ADP, and the actual free-agent pool. When
the flag is omitted, FantasyPros enrichment is attempted but provider failures
produce a warning instead of aborting the MFL sync.

## Defensive snap participation

Run `sync_identities` first so PFR aliases resolve to canonical player IDs, then
import one season of game-level snap facts from nflverse:

```json
{
  "action": "sync_snap_counts",
  "season": 2025
}
```

The sync archives every resolved player row from the nflverse snap-count feed,
including offense, defense, and special-teams participation, in the
versioned league-data bucket at `snap-counts/<season>/latest.json`, then indexes
each canonical player/game in the dedicated player-game DynamoDB table.
The original CSV is also retained by content hash under
`source-data/nflverse-snap-counts/<season>/`.
Percentages are fractions from 0 through 1, so `0.83` represents 83%. The
response reports unresolved PFR player IDs rather than guessing identity
matches.

Each normalized season has a content fingerprint in DynamoDB. The scheduled
nflverse sync downloads the current-season release daily but performs no S3 or
DynamoDB writes when the normalized records have not changed. When they do
change, the season is reconciled so corrected and removed source rows do not
leave stale player-game items. See
[the player-game table design](docs/player-game-stats-table.md).

Each defensive fact also stores the corresponding team's defensive snap total,
derived from the highest-participation player row for that game and team.
Downstream models can therefore aggregate usage as
`sum(player snaps) / sum(team snaps)` instead of averaging rounded game
percentages.

Canonical players can be queried directly through the Lambda action:

```json
{
  "action": "get_snap_counts",
  "player_ids": ["player-canonical-id"],
  "seasons": [2024, 2025],
  "position_groups": ["LB"]
}
```

The authenticated API exposes the same query as:

```text
GET /v1/players/snaps?player_ids=player-canonical-id&seasons=2024,2025&position_groups=LB
```

Results remain game-level facts so a future model can calculate rolling or
weighted trends from snap totals instead of averaging percentages across games.
The source dataset is provided by the
[nflverse data project](https://github.com/nflverse/nflverse-data) under
CC-BY-4.0 and is derived from Pro Football Reference game-level snap counts.

## Comprehensive player statistics

Import the complete weekly player-stat row for a season:

```json
{
  "action": "sync_player_stats",
  "season": 2025
}
```

The importer resolves nflverse/GSIS player IDs to canonical player IDs and
stores passing, rushing, receiving, defensive, return, kicking, punting, and
fantasy metrics in the player-game DynamoDB table. Numeric source columns are
stored under `metrics`; non-numeric source columns are retained under
`attributes`. New nflverse columns are ingested automatically.

The linked `player_stats` release contains the comprehensive weekly CSV through
2024. The importer automatically falls back to the successor `stats_player`
release for 2025 and later seasons. Each original CSV is archived by content
hash under `source-data/nflverse-player-stats/<season>/`.

Query one or more canonical players through Lambda:

```json
{
  "action": "get_player_stats",
  "player_ids": ["player-canonical-id"],
  "seasons": [2024, 2025]
}
```

The authenticated API exposes the same data:

```text
GET /v1/players/stats?player_ids=player-canonical-id&seasons=2024,2025
```

## Depth charts

Import one season from nflverse's `depth_charts` release:

```json
{
  "action": "sync_depth_charts",
  "season": 2026
}
```

The importer supports both nflverse schemas. Seasons through 2024 contain
weekly depth-team observations. Seasons from 2025 onward contain timestamped
ESPN depth-chart snapshots with position slots and ranks. Repeated identical
snapshots are stored as one stable-role interval with `observed_at` and
`last_seen_at`; a change in position or rank starts a new observation. This
preserves promotion history without storing hundreds of thousands of duplicate
daily rows.

GSIS IDs are resolved to canonical players, with ESPN IDs used when a modern
row has no GSIS ID. The original CSV is archived under
`source-data/nflverse-depth-charts/<season>/` and unchanged releases do not
rewrite DynamoDB.

Query canonical players through Lambda:

```json
{
  "action": "get_depth_charts",
  "player_ids": ["player-canonical-id"],
  "seasons": [2025, 2026]
}
```

The authenticated API exposes the same data:

```text
GET /v1/players/depth-charts?player_ids=player-canonical-id&seasons=2025,2026
```

Rank the current MFL league's defensive free agents by sustained increases in
defensive snap participation:

```json
{
  "action": "top_defensive_free_agent_trends",
  "season": 2026,
  "league_id": "79286",
  "seasons": [2023, 2024, 2025],
  "limit": 10
}
```

The action reads the live MFL free-agent pool, resolves MFL IDs through the
canonical identity table, queries the requested player histories from DynamoDB,
and returns only the highest-ranked `rising` signals. Seasons that have not yet
been migrated transparently fall back to the S3 archive. When `seasons` is
omitted, it defaults to the requested league season and the two before it, so
the latest games are always included and the windows can span into the prior
season early in a season;
`limit` defaults to 10 and counts players after every filter below.

`games` (3-8, default 3) sets the snap-share window: the last N games are
compared with the N games before them, and a rise must be confirmed by
two-thirds of the recent games, rounded up (2 of 3, 3 of 4, 4 of 5, 4 of 6,
5 of 7, 6 of 8). A player needs 2N games of history for a signal. The
response reports `games`, and `config` carries the model's windows.

Filter by age with `age` (1-60) and `age_op` (`lt`, `lte`, `gt` or `gte`;
`lt` when omitted), using each player's age today (UTC): `age=28&age_op=gte`
returns rising free agents 28 or older. `max_age=28` is shorthand for
`age=28&age_op=lt` and cannot be combined with them. Players with no birthdate
in the identity table are always kept, with `age: null`; each trend reports the
player's `age`, and `excluded_by_age` counts the rising players the filter
removed.

Players must also be playing now: a free agent's last N regular-season games
must all fall within the last `recency_weeks` NFL regular-season weeks played
(default N + 3, so 6 for 3 games and 11 for 8; max 18; `0` turns the filter
off).
Weeks come from the stored NFL schedule, which `sync_snap_counts` writes for
each season it syncs, so sync the league season and the one before it.
Postseason games count for neither the window nor the player. The response
reports `recency_window` (`from_season`/`from_week`) and `excluded_by_recency`.
Bye weeks are not yet accounted for.

Filter by position with `positions` (comma-separated `DE`, `DT`, `LB`, `CB`,
`S`, from the player's MFL position) and `position_mode` (`include`, the
default, or `exclude`): `positions=CB,S&position_mode=exclude` returns the top
rising front-seven players. `position_groups` (`DL`, `LB`, `DB`) still narrows
by group and can be combined with `positions`. The response echoes
`age_filter`, `positions`, `position_mode` and `position_groups` when set.

Each trend carries the player's `pfr_player_id` and `mfl_player_id` for
links, and `season_points` (`points`, `games`, `points_per_game`): his
league-scored fantasy points so far this season from MFL's `get_player_scores`
YTD and AVG exports, as of the list's build. A free agent MFL has not scored
has zero points. Points supplement the snap trends and never fail the build:
when MFL's scores cannot be loaded, `points_available` is false and trends
omit `season_points`. The saved list also keeps every scored defensive
player's points, keyed by canonical player ID, for roster comparisons.

The full rising list, every position and age with no limit, is saved for
every window to `free-agent-trends/<season>/<league>/games-<N>.json` (N = 3
to 8) in the league data bucket, so filtered requests read one object instead
of rebuilding. A rebuild loads MFL, identity, snap and points data once and
runs the model for all six windows. It is rebuilt at
the end of every `sync_mfl` (for that snapshot's league) and every
`sync_snap_counts` that stored new data (for each saved list whose default
snap seasons include the synced season). A failed rebuild becomes a sync
warning, not a failure, and a failed save counts as a failed rebuild. A
request rebuilds and saves all six lists when its window's list is missing, unreadable,
from an older format, older than the league's newest snapshot, or built from
snap data whose stored dataset version has since changed, so a failed or
overlapping rebuild corrects itself on the next request. Requests with non-default `seasons`, or a `recency_weeks`
other than the window's default, are built for that request alone and not
saved. `list_built_at` and `saved` report
where the trends came from.

`GET /v1/roster/defensive-comparison?season=2026&league_id=79286&franchise_id=0005&games=3`
(action `defensive_roster_comparison`; `games` as above, default 3, so both
sides of a comparison use the same windows) returns the franchise's rostered
defensive players (DE, DT, LB, CB, S; active, injured reserve and taxi) from
its latest snapshot, for comparing with rising free agents. Each player has
the same usage-model trend the free agents have, whatever its signal, plus
`status`, `pfr_player_id`, `mfl_player_id` and `season_points`, which come
from the saved free-agent list's league-wide points table (building it if
there is no current one). A player MFL has not scored this season has zero
points and no MFL ID. `points_available` is false, and points are omitted,
when they cannot be loaded.

The model compares a raw-snap-weighted N-game baseline with the N most recent
games (N = `games`, default 3). PFR's stored per-game `defense_snap_pct` is
used directly in the weekly trend and is used to confirm that enough recent
games (two-thirds of N, rounded up) show a 10-point or larger increase. The multi-game windows remain weighted as
`sum(defense_snaps) / sum(team_defense_snaps)` rather than averaging percentages.

The authenticated API exposes the same result:

```text
GET /v1/free-agents/defensive-trends?season=2026&league_id=79286&seasons=2024,2025,2026&limit=10
```

Analyze the latest stored snapshot by joining its canonical roster IDs to the
player profiles in DynamoDB:

```json
{
  "action": "analyze",
  "season": 2026,
  "league_id": "79286",
  "franchise_id": "0005",
  "projection_fallback": "auto",
  "cap_relief_target": 10
}
```

`projection_fallback` accepts `auto`, `historical`, or `none`. `auto` uses the
persisted MFL league-scored history unless explicit projections cover the full
roster, preventing a partial provider response from silently excluding players. The
response includes the exact snapshot timestamp used, cap and roster compliance,
draft-pick fit, taxi eligibility, and replacement-aware drop classifications.
FantasyPros dynasty rank and its transparent rank-derived market value are also
persisted for rostered players. Drop analysis uses them to protect tradeable
assets and can recommend a multi-player cut package that meets the cap target.
Replacement options are specific players in the current MFL free-agent pool.
The sync reads the prior three seasons of successful blind-bid waivers and uses
the position-level median, 75th percentile, and 90th percentile winning bids to
report an estimated acquisition salary, competition, and confidence. Each option
shows gross and net cap relief, roster impact, BBID-budget fit, and current MFL
lock status. Pending and losing bids are not exposed by MFL and remain explicitly
outside the model.
The response contains separate offense and IDP rookie boards built only from
players currently in MFL's free-agent rookie pool. Official FantasyPros
rookie/dynasty ECR and preseason PPR projections provide the top-of-board signal.
MFL's read-only aggregate ADP from recent real rookie-only drafts matching the
league size adds a deeper market signal; the 5% selection cutoff typically reaches
about six rounds in a 12-team league.
Each board reports ranked and unranked candidate counts and retains unranked MFL
rookies instead of silently dropping them. Market values are a transparent
exponential transform of ECR for ordering; rookie ADP remains separately visible,
and offense and IDP values are not compared across boards.

The Lambda reads both provider credentials from the configured Secrets Manager
secret:

```json
{
  "api_key": "read-only-owner-api-key",
  "fantasypros_api_key": "personal-fantasypros-api-key"
}
```

For MFL, `user_cookie` can replace `api_key`; the owner API key is preferable
because it cannot authorize MFL imports. FantasyPros data use is subject to the
API account's license and must remain personal/non-commercial unless a different
license is obtained. MFL team snapshots sync on EventBridge Scheduler around
the league's blind-bid waiver runs (Sat 11:00, Sun 12:00 and Wed 11:00 ET): once
about two hours before each run and again 15 minutes after it, September through
January. `mfl_sync_schedules` holds the cron expressions, evaluated in
`mfl_sync_schedule_timezone` (`America/New_York`); set it to `{}` to disable
scheduling. `mfl_sync_year` defaults to null, so the season is derived the same
way as for nflverse below. The current nflverse season is checked daily by default: when
`nflverse_sync_year` and `nflverse_depth_chart_sync_year` are unset, the Lambda
derives the season from the date (September onward is the new season; January
through August is the previous one). Set either variable to pin a season, or
set `nflverse_sync_schedule_expression = null` to disable the schedule. A sync
request that omits `season` uses the same derived season.
