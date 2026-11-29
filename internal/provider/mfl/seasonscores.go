package mflsync

import (
	"math"
	"sort"
)

// SeasonScore is one defensive player's league-scored points so far this
// season. Games is derived from the total and MFL's per-game average, as the
// historical points are, and is zero when the average is missing.
type SeasonScore struct {
	MFLID         string  `json:"mfl_id"`
	Points        float64 `json:"points"`
	Games         int     `json:"games"`
	PointsPerGame float64 `json:"points_per_game"`
}

// DefensiveSeasonScores joins MFL's YTD and AVG playerScores exports for the
// players whose get_players position is defensive (DL, LB or DB), sorted by
// MFL ID. Players MFL lists without a total are left out.
func DefensiveSeasonScores(playersPayload, totalsPayload, averagesPayload map[string]any) []SeasonScore {
	catalog := parseCatalog(playersPayload)
	totals := playerScores(totalsPayload)
	averages := playerScores(averagesPayload)
	result := make([]SeasonScore, 0, len(totals))
	for id, total := range totals {
		metadata, ok := catalog[id]
		if !ok || defensivePositionGroup(metadata.Position) == "" {
			continue
		}
		score := SeasonScore{MFLID: id, Points: total, PointsPerGame: averages[id]}
		if score.PointsPerGame != 0 {
			if games := int(math.Round(math.Abs(total / score.PointsPerGame))); games > 0 && games <= 21 {
				score.Games = games
			}
		}
		result = append(result, score)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].MFLID < result[j].MFLID })
	return result
}
