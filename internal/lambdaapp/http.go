package lambdaapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/tyler180/dynasty-ff-backend/internal/app/freeagenttrends"
	"github.com/tyler180/dynasty-ff-backend/internal/domain/league"
	"github.com/tyler180/dynasty-ff-backend/internal/features/history"
	"github.com/tyler180/dynasty-ff-backend/internal/identity/player"
)

const maxHTTPBodyBytes = 1 << 20

type ActionHandler interface {
	Handle(context.Context, Request) (Response, error)
}

// HTTPHandler exposes a deliberately small HTTP surface. API Gateway owns
// authentication; this adapter owns route-to-action authorization so a caller
// cannot smuggle an arbitrary Lambda action through an authenticated route.
type HTTPHandler struct {
	actions ActionHandler
}

func NewHTTPHandler(actions ActionHandler) (*HTTPHandler, error) {
	if actions == nil {
		return nil, fmt.Errorf("action handler is required")
	}
	return &HTTPHandler{actions: actions}, nil
}

func (h *HTTPHandler) Handle(ctx context.Context, event events.APIGatewayV2HTTPRequest) events.APIGatewayV2HTTPResponse {
	method := strings.ToUpper(strings.TrimSpace(event.RequestContext.HTTP.Method))
	path := strings.TrimSuffix(event.RawPath, "/")
	if path == "" {
		path = "/"
	}

	var (
		request Request
		err     error
	)
	switch method + " " + path {
	case http.MethodGet + " /health":
		request = Request{Action: ActionHealth}
	case http.MethodPost + " /v1/analyze":
		request, err = decodeAnalyzeRequest(event)
	case http.MethodPost + " /v1/snapshots/sync":
		request, err = decodeSnapshotSyncRequest(event)
	case http.MethodGet + " /v1/snapshots/latest":
		request, err = decodeSnapshotRequest(ActionLatestSnapshot, event.QueryStringParameters)
	case http.MethodGet + " /v1/snapshots/at":
		request, err = decodeSnapshotRequest(ActionSnapshotAt, event.QueryStringParameters)
	case http.MethodGet + " /v1/players/snaps":
		request, err = decodeSnapCountRequest(event.QueryStringParameters)
	case http.MethodGet + " /v1/players/stats":
		request, err = decodePlayerStatsRequest(event.QueryStringParameters)
	case http.MethodGet + " /v1/players/depth-charts":
		request, err = decodeDepthChartRequest(event.QueryStringParameters)
	case http.MethodGet + " /v1/roster/defensive-comparison":
		request, err = decodeDefensiveRosterComparisonRequest(event.QueryStringParameters)
	case http.MethodGet + " /v1/free-agents/defensive-trends":
		request, err = decodeDefensiveFreeAgentTrendRequest(event.QueryStringParameters)
	default:
		return jsonHTTPResponse(http.StatusNotFound, errorBody{Error: "not_found", Message: "route not found"})
	}
	if err != nil {
		return jsonHTTPResponse(http.StatusBadRequest, errorBody{Error: "invalid_request", Message: err.Error()})
	}

	response, err := h.actions.Handle(ctx, request)
	if err != nil {
		log.Printf("HTTP action %s failed: %v", request.Action, err)
		return jsonHTTPResponse(http.StatusInternalServerError, errorBody{
			Error: "action_failed", Message: "the requested operation could not be completed",
		})
	}
	status := http.StatusOK
	if response.Status == "accepted" {
		status = http.StatusAccepted
	}
	return jsonHTTPResponse(status, response)
}

func decodeDepthChartRequest(query map[string]string) (Request, error) {
	request := Request{Action: ActionGetDepthCharts}
	for _, value := range strings.Split(query["player_ids"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			request.PlayerIDs = append(request.PlayerIDs, player.ID(value))
		}
	}
	for _, value := range strings.Split(query["seasons"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			season, err := strconv.Atoi(value)
			if err != nil {
				return Request{}, fmt.Errorf("seasons must be comma-separated years")
			}
			request.Seasons = append(request.Seasons, season)
		}
	}
	if err := (history.DepthChartQuery{PlayerIDs: request.PlayerIDs, Seasons: request.Seasons}).Validate(); err != nil {
		return Request{}, err
	}
	return request, nil
}

func decodePlayerStatsRequest(query map[string]string) (Request, error) {
	request := Request{Action: ActionGetPlayerStats}
	for _, value := range strings.Split(query["player_ids"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			request.PlayerIDs = append(request.PlayerIDs, player.ID(value))
		}
	}
	for _, value := range strings.Split(query["seasons"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			season, err := strconv.Atoi(value)
			if err != nil {
				return Request{}, fmt.Errorf("seasons must be comma-separated years")
			}
			request.Seasons = append(request.Seasons, season)
		}
	}
	if err := (history.PlayerStatsQuery{PlayerIDs: request.PlayerIDs, Seasons: request.Seasons}).Validate(); err != nil {
		return Request{}, err
	}
	return request, nil
}

func decodeSnapCountRequest(query map[string]string) (Request, error) {
	request := Request{Action: ActionGetSnapCounts}
	for _, value := range strings.Split(query["player_ids"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			request.PlayerIDs = append(request.PlayerIDs, player.ID(value))
		}
	}
	for _, value := range strings.Split(query["seasons"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			season, err := strconv.Atoi(value)
			if err != nil {
				return Request{}, fmt.Errorf("seasons must be comma-separated years")
			}
			request.Seasons = append(request.Seasons, season)
		}
	}
	for _, value := range strings.Split(query["position_groups"], ",") {
		if value = strings.ToUpper(strings.TrimSpace(value)); value != "" {
			request.PositionGroups = append(request.PositionGroups, value)
		}
	}
	if err := (history.SnapQuery{PlayerIDs: request.PlayerIDs, Seasons: request.Seasons, PositionGroups: request.PositionGroups}).Validate(); err != nil {
		return Request{}, err
	}
	return request, nil
}

func decodeDefensiveRosterComparisonRequest(query map[string]string) (Request, error) {
	season, err := strconv.Atoi(strings.TrimSpace(query["season"]))
	if err != nil || season < 2012 || season > 2100 {
		return Request{}, fmt.Errorf("season must be between 2012 and 2100")
	}
	leagueID := league.ID(strings.TrimSpace(query["league_id"]))
	franchiseID := league.FranchiseID(strings.TrimSpace(query["franchise_id"]))
	if leagueID == "" || franchiseID == "" {
		return Request{}, fmt.Errorf("league_id and franchise_id are required")
	}
	games, err := decodeGames(query)
	if err != nil {
		return Request{}, err
	}
	return Request{Action: ActionDefensiveRosterComparison, Season: season, LeagueID: leagueID, FranchiseID: franchiseID, Games: games}, nil
}

// decodeGames reads the optional snap-share window; absent is zero, the
// default.
func decodeGames(query map[string]string) (int, error) {
	value := strings.TrimSpace(query["games"])
	if value == "" {
		return 0, nil
	}
	games, err := strconv.Atoi(value)
	if err != nil || games < freeagenttrends.MinGames || games > freeagenttrends.MaxGames {
		return 0, fmt.Errorf("games must be between %d and %d", freeagenttrends.MinGames, freeagenttrends.MaxGames)
	}
	return games, nil
}

func decodeDefensiveFreeAgentTrendRequest(query map[string]string) (Request, error) {
	season, err := strconv.Atoi(strings.TrimSpace(query["season"]))
	if err != nil || season < 2000 || season > 2100 {
		return Request{}, fmt.Errorf("season must be between 2000 and 2100")
	}
	leagueID := league.ID(strings.TrimSpace(query["league_id"]))
	if leagueID == "" {
		return Request{}, fmt.Errorf("league_id is required")
	}
	request := Request{Action: ActionTopDefensiveFreeAgentTrends, Season: season, LeagueID: leagueID}
	for _, value := range strings.Split(query["seasons"], ",") {
		if value = strings.TrimSpace(value); value != "" {
			snapSeason, parseErr := strconv.Atoi(value)
			if parseErr != nil || snapSeason < 2012 || snapSeason > 2100 {
				return Request{}, fmt.Errorf("seasons must be comma-separated years")
			}
			request.Seasons = append(request.Seasons, snapSeason)
		}
	}
	if value := strings.TrimSpace(query["limit"]); value != "" {
		request.Limit, err = strconv.Atoi(value)
		if err != nil || request.Limit < 1 || request.Limit > 50 {
			return Request{}, fmt.Errorf("limit must be between 1 and 50")
		}
	}
	if request.Games, err = decodeGames(query); err != nil {
		return Request{}, err
	}
	if value := strings.TrimSpace(query["max_age"]); value != "" {
		request.MaxAge, err = strconv.Atoi(value)
		if err != nil || request.MaxAge < 1 || request.MaxAge > 60 {
			return Request{}, fmt.Errorf("max_age must be between 1 and 60")
		}
	}
	if value := strings.TrimSpace(query["recency_weeks"]); value != "" {
		weeks, err := strconv.Atoi(value)
		if err != nil || weeks < 0 || weeks > 18 {
			return Request{}, fmt.Errorf("recency_weeks must be between 0 (no filter) and 18")
		}
		request.RecencyWeeks = &weeks
	}
	if value := strings.TrimSpace(query["age"]); value != "" {
		request.Age, err = strconv.Atoi(value)
		if err != nil || request.Age < 1 || request.Age > 60 {
			return Request{}, fmt.Errorf("age must be between 1 and 60")
		}
	}
	if value := strings.ToLower(strings.TrimSpace(query["age_op"])); value != "" {
		switch value {
		case "lt", "lte", "gt", "gte":
			request.AgeOp = value
		default:
			return Request{}, fmt.Errorf("age_op must be lt, lte, gt or gte")
		}
	}
	if request.MaxAge > 0 && (request.Age > 0 || request.AgeOp != "") {
		return Request{}, fmt.Errorf("use either max_age or age with age_op, not both")
	}
	if request.AgeOp != "" && request.Age == 0 {
		return Request{}, fmt.Errorf("age_op needs an age")
	}
	for _, value := range strings.Split(query["positions"], ",") {
		switch position := strings.ToUpper(strings.TrimSpace(value)); position {
		case "":
		case "DE", "DT", "LB", "CB", "S":
			request.Positions = append(request.Positions, position)
		default:
			return Request{}, fmt.Errorf("positions must be comma-separated DE, DT, LB, CB or S")
		}
	}
	if value := strings.ToLower(strings.TrimSpace(query["position_mode"])); value != "" {
		if value != "include" && value != "exclude" {
			return Request{}, fmt.Errorf("position_mode must be include or exclude")
		}
		request.PositionMode = value
	}
	for _, value := range strings.Split(query["position_groups"], ",") {
		switch group := strings.ToUpper(strings.TrimSpace(value)); group {
		case "":
		case "DL", "LB", "DB":
			request.PositionGroups = append(request.PositionGroups, group)
		default:
			return Request{}, fmt.Errorf("position_groups must be comma-separated DL, LB or DB")
		}
	}
	return request, nil
}

type analyzeHTTPBody struct {
	Season             int                `json:"season"`
	LeagueID           league.ID          `json:"league_id"`
	FranchiseID        league.FranchiseID `json:"franchise_id"`
	CapReliefTarget    float64            `json:"cap_relief_target,omitempty"`
	ProjectionFallback string             `json:"projection_fallback,omitempty"`
}

type snapshotSyncHTTPBody struct {
	Season      int                `json:"season"`
	LeagueID    league.ID          `json:"league_id"`
	FranchiseID league.FranchiseID `json:"franchise_id"`
	Mode        string             `json:"mode"`
}

func decodeAnalyzeRequest(event events.APIGatewayV2HTTPRequest) (Request, error) {
	var input analyzeHTTPBody
	if err := decodeJSONBody(event, &input); err != nil {
		return Request{}, err
	}
	if err := validateLeagueCoordinates(input.Season, input.LeagueID, input.FranchiseID); err != nil {
		return Request{}, err
	}
	if input.CapReliefTarget < 0 {
		return Request{}, fmt.Errorf("cap_relief_target cannot be negative")
	}
	if input.ProjectionFallback != "" && input.ProjectionFallback != "auto" && input.ProjectionFallback != "historical" && input.ProjectionFallback != "none" {
		return Request{}, fmt.Errorf("projection_fallback must be auto, historical, or none")
	}
	return Request{
		Action: ActionAnalyze, Season: input.Season, LeagueID: input.LeagueID,
		FranchiseID: input.FranchiseID, CapReliefTarget: input.CapReliefTarget,
		ProjectionFallback: input.ProjectionFallback,
	}, nil
}

func decodeSnapshotSyncRequest(event events.APIGatewayV2HTTPRequest) (Request, error) {
	var input snapshotSyncHTTPBody
	if err := decodeJSONBody(event, &input); err != nil {
		return Request{}, err
	}
	if err := validateLeagueCoordinates(input.Season, input.LeagueID, input.FranchiseID); err != nil {
		return Request{}, err
	}
	var liveDraft bool
	switch input.Mode {
	case "", "team":
	case "draft":
		liveDraft = true
	default:
		return Request{}, fmt.Errorf("mode must be team or draft")
	}
	includeDraft := true
	return Request{
		Action: ActionStartMFLSync, Season: input.Season, LeagueID: input.LeagueID,
		FranchiseID: input.FranchiseID, IncludeDraft: &includeDraft, LiveDraft: liveDraft,
	}, nil
}

func decodeJSONBody(event events.APIGatewayV2HTTPRequest, destination any) error {
	contentType := strings.TrimSpace(event.Headers["content-type"])
	if contentType == "" {
		contentType = strings.TrimSpace(event.Headers["Content-Type"])
	}
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			return fmt.Errorf("content-type must be application/json")
		}
	}

	body := []byte(event.Body)
	if event.IsBase64Encoded {
		decoded, err := base64.StdEncoding.DecodeString(event.Body)
		if err != nil {
			return fmt.Errorf("body is not valid base64")
		}
		body = decoded
	}
	if len(body) == 0 {
		return fmt.Errorf("JSON body is required")
	}
	if len(body) > maxHTTPBodyBytes {
		return fmt.Errorf("request body exceeds 1 MiB")
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return err
	}
	return nil
}

func decodeSnapshotRequest(action string, query map[string]string) (Request, error) {
	season, err := strconv.Atoi(strings.TrimSpace(query["season"]))
	if err != nil {
		return Request{}, fmt.Errorf("season must be an integer")
	}
	request := Request{
		Action: action, Season: season, LeagueID: league.ID(strings.TrimSpace(query["league_id"])),
		FranchiseID: league.FranchiseID(strings.TrimSpace(query["franchise_id"])),
	}
	if err := validateLeagueCoordinates(request.Season, request.LeagueID, request.FranchiseID); err != nil {
		return Request{}, err
	}
	if action == ActionSnapshotAt {
		request.ObservedAt = strings.TrimSpace(query["observed_at"])
		if request.ObservedAt == "" {
			return Request{}, fmt.Errorf("observed_at is required")
		}
		if _, err := time.Parse(time.RFC3339Nano, request.ObservedAt); err != nil {
			return Request{}, fmt.Errorf("observed_at must be RFC3339")
		}
	}
	return request, nil
}

func validateLeagueCoordinates(season int, leagueID league.ID, franchiseID league.FranchiseID) error {
	if season < 2000 || season > 2100 {
		return fmt.Errorf("season must be between 2000 and 2100")
	}
	if strings.TrimSpace(string(leagueID)) == "" {
		return fmt.Errorf("league_id is required")
	}
	if strings.TrimSpace(string(franchiseID)) == "" {
		return fmt.Errorf("franchise_id is required")
	}
	return nil
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return fmt.Errorf("JSON body must contain exactly one object")
	} else if err != io.EOF {
		return fmt.Errorf("invalid trailing JSON: %w", err)
	}
	return nil
}

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func jsonHTTPResponse(status int, body any) events.APIGatewayV2HTTPResponse {
	payload, err := json.Marshal(body)
	if err != nil {
		status = http.StatusInternalServerError
		payload = []byte(`{"error":"internal_error","message":"response encoding failed"}`)
	}
	return events.APIGatewayV2HTTPResponse{
		StatusCode: status,
		Headers: map[string]string{
			"content-type":  "application/json; charset=utf-8",
			"cache-control": "no-store",
		},
		Body: string(payload),
	}
}
