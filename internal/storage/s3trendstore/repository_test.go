package s3trendstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type fakeS3 struct {
	objects map[string][]byte
	getErr  error
	// pageSize, when positive, splits listings into pages of that many keys.
	pageSize int
}

func (f *fakeS3) PutObject(_ context.Context, input *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	payload, err := io.ReadAll(input.Body)
	if err != nil {
		return nil, err
	}
	f.objects[aws.ToString(input.Key)] = payload
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) GetObject(_ context.Context, input *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	payload, ok := f.objects[aws.ToString(input.Key)]
	if !ok {
		return nil, &types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(payload))}, nil
}

func (f *fakeS3) ListObjectsV2(_ context.Context, input *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	var keys []string
	for key := range f.objects {
		if strings.HasPrefix(key, aws.ToString(input.Prefix)) && key > aws.ToString(input.ContinuationToken) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	output := &s3.ListObjectsV2Output{}
	if f.pageSize > 0 && len(keys) > f.pageSize {
		keys = keys[:f.pageSize]
		output.IsTruncated = aws.Bool(true)
		output.NextContinuationToken = aws.String(keys[len(keys)-1])
	}
	for _, key := range keys {
		output.Contents = append(output.Contents, types.Object{Key: aws.String(key)})
	}
	return output, nil
}

func TestTrendListRoundTrip(t *testing.T) {
	client := &fakeS3{objects: map[string][]byte{}}
	repository, err := New(client, "league-data")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := repository.GetTrendList(context.Background(), 2026, "79286", 3); ok || err != nil {
		t.Fatalf("missing list: ok = %v, err = %v", ok, err)
	}
	if err := repository.PutTrendList(context.Background(), 2026, "79286", 3, []byte(`{"games":3}`)); err != nil {
		t.Fatal(err)
	}
	if err := repository.PutTrendList(context.Background(), 2026, "79286", 8, []byte(`{"games":8}`)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"free-agent-trends/2026/79286/games-3.json", "free-agent-trends/2026/79286/games-8.json"} {
		if _, ok := client.objects[key]; !ok {
			t.Fatalf("missing %s in %v", key, client.objects)
		}
	}
	// Each window reads back its own list.
	for games, want := range map[int]string{3: `{"games":3}`, 8: `{"games":8}`} {
		payload, ok, err := repository.GetTrendList(context.Background(), 2026, "79286", games)
		if err != nil || !ok || string(payload) != want {
			t.Fatalf("games %d: payload = %s, ok = %v, err = %v", games, payload, ok, err)
		}
	}
	if _, ok, err := repository.GetTrendList(context.Background(), 2026, "79286", 5); ok || err != nil {
		t.Fatalf("unsaved window: ok = %v, err = %v", ok, err)
	}
}

func TestTrendListRejectsBadKeysAndEmptyPayload(t *testing.T) {
	repository, _ := New(&fakeS3{objects: map[string][]byte{}}, "league-data")
	tests := []struct {
		name    string
		season  int
		league  string
		games   int
		payload []byte
		wantErr string
	}{
		{"season too early", 1999, "79286", 3, []byte("{}"), "league season is invalid"},
		{"blank league", 2026, " ", 3, []byte("{}"), "league ID is required"},
		{"path in league", 2026, "../x", 3, []byte("{}"), "cannot contain path separators"},
		{"zero games", 2026, "79286", 0, []byte("{}"), "games must be between"},
		{"too many games", 2026, "79286", 100, []byte("{}"), "games must be between"},
		{"empty payload", 2026, "79286", 3, nil, "is empty"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := repository.PutTrendList(context.Background(), test.season, test.league, test.games, test.payload)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("err = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestGetTrendListReportsReadFailure(t *testing.T) {
	repository, _ := New(&fakeS3{objects: map[string][]byte{}, getErr: errors.New("access denied")}, "league-data")
	_, ok, err := repository.GetTrendList(context.Background(), 2026, "79286", 3)
	if ok || err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
}

func TestTrendListLeaguesPagesAndIgnoresOtherKeys(t *testing.T) {
	client := &fakeS3{pageSize: 1, objects: map[string][]byte{
		"free-agent-trends/2026/79286/games-3.json": {1},
		"free-agent-trends/2026/79286/games-8.json": {1},
		// A league saved only under the old key name is still listed.
		"free-agent-trends/2026/11111/latest.json":   {1},
		"free-agent-trends/2026/33333/notes.txt":     {1},
		"free-agent-trends/2026/44444/nested/a.json": {1},
		"free-agent-trends/2025/22222/games-3.json":  {1},
		"snapshots/2026/79286/0005/a.json":           {1},
	}}
	repository, _ := New(client, "league-data")
	leagues, err := repository.TrendListLeagues(context.Background(), 2026)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"11111", "79286"}; !slices.Equal(leagues, want) {
		t.Fatalf("leagues = %v, want %v", leagues, want)
	}
}
