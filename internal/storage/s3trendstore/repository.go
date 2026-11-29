// Package s3trendstore saves each league season's full defensive free-agent
// rising list as one JSON object, so filtered requests skip the rebuild.
package s3trendstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	keyPrefix = "free-agent-trends"
	fileName  = "latest.json"
)

type Client interface {
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

type Repository struct {
	client Client
	bucket string
}

func New(client Client, bucket string) (*Repository, error) {
	if client == nil {
		return nil, fmt.Errorf("S3 client is required")
	}
	if strings.TrimSpace(bucket) == "" {
		return nil, fmt.Errorf("S3 league data bucket is required")
	}
	return &Repository{client: client, bucket: bucket}, nil
}

func NewFromConfig(config aws.Config, bucket string) (*Repository, error) {
	return New(s3.NewFromConfig(config), bucket)
}

// GetTrendList reads free-agent-trends/<season>/<league>/latest.json; ok is
// false when it does not exist.
func (r *Repository) GetTrendList(ctx context.Context, leagueSeason int, leagueID string) ([]byte, bool, error) {
	key, err := listKey(leagueSeason, leagueID)
	if err != nil {
		return nil, false, err
	}
	output, err := r.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(r.bucket), Key: aws.String(key)})
	if err != nil {
		var notFound *types.NoSuchKey
		if errors.As(err, &notFound) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("get free-agent trend list from S3: %w", err)
	}
	defer output.Body.Close()
	payload, err := io.ReadAll(output.Body)
	if err != nil {
		return nil, false, fmt.Errorf("read free-agent trend list from S3: %w", err)
	}
	return payload, true, nil
}

// PutTrendList replaces the league season's saved list.
func (r *Repository) PutTrendList(ctx context.Context, leagueSeason int, leagueID string, payload []byte) error {
	key, err := listKey(leagueSeason, leagueID)
	if err != nil {
		return err
	}
	if len(payload) == 0 {
		return fmt.Errorf("free-agent trend list is empty")
	}
	_, err = r.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(r.bucket), Key: aws.String(key),
		Body: bytes.NewReader(payload), ContentType: aws.String("application/json"),
	})
	if err != nil {
		return fmt.Errorf("put free-agent trend list in S3: %w", err)
	}
	return nil
}

// TrendListLeagues returns the leagues with a saved list for the season, sorted.
func (r *Repository) TrendListLeagues(ctx context.Context, leagueSeason int) ([]string, error) {
	if leagueSeason < 2000 || leagueSeason > 2100 {
		return nil, fmt.Errorf("league season is invalid")
	}
	prefix := keyPrefix + "/" + strconv.Itoa(leagueSeason) + "/"
	var leagues []string
	var token *string
	for {
		output, err := r.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(r.bucket), Prefix: aws.String(prefix), ContinuationToken: token,
		})
		if err != nil {
			return nil, fmt.Errorf("list free-agent trend lists in S3: %w", err)
		}
		for _, object := range output.Contents {
			// Only <prefix><league>/latest.json counts; anything else is ignored.
			league, ok := strings.CutSuffix(strings.TrimPrefix(aws.ToString(object.Key), prefix), "/"+fileName)
			if ok && safeSegment(league) {
				leagues = append(leagues, league)
			}
		}
		if !aws.ToBool(output.IsTruncated) {
			break
		}
		if output.NextContinuationToken == nil {
			return nil, fmt.Errorf("list free-agent trend lists in S3: truncated response has no continuation token")
		}
		token = output.NextContinuationToken
	}
	sort.Strings(leagues)
	return leagues, nil
}

func listKey(leagueSeason int, leagueID string) (string, error) {
	if leagueSeason < 2000 || leagueSeason > 2100 {
		return "", fmt.Errorf("league season is invalid")
	}
	leagueID = strings.TrimSpace(leagueID)
	if !safeSegment(leagueID) {
		return "", fmt.Errorf("league ID is required and cannot contain path separators")
	}
	return keyPrefix + "/" + strconv.Itoa(leagueSeason) + "/" + leagueID + "/" + fileName, nil
}

func safeSegment(value string) bool {
	return value != "" && value != "." && value != ".." && !strings.ContainsAny(value, `/\`)
}
