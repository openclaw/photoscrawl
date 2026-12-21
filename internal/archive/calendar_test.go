package archive

import (
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/openclaw/crawlkit/store"
)

func TestSimilarDayUsesSeedTimezone(t *testing.T) {
	for _, tc := range []struct {
		zone       string
		wantStrong bool
	}{{"America/New_York", false}, {"Missing/Zone", true}, {"", true}} {
		t.Run(tc.zone, func(t *testing.T) {
			ctx := t.Context()
			paths := similarFixture(t)
			db, err := store.Open(ctx, store.Options{Path: paths.Database, Schema: Schema, SchemaVersion: SchemaVersion})
			if err != nil {
				t.Fatal(err)
			}
			// Over 24 hours apart, still the same local day when the clocks fall back.
			execTestSQL(t, db.DB(), `update asset set creation_date='2025-11-02T04:15:00Z', timezone_name=? where id='seed'`, tc.zone)
			execTestSQL(t, db.DB(), `update asset set creation_date='2025-11-03T04:45:00Z', timezone_name='UTC' where id='strong'`)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			result, err := Similar(ctx, paths, SimilarOptions{ID: "seed", Limit: 30})
			if err != nil {
				t.Fatal(err)
			}
			if got := hasSimilarID(result.Assets, "strong"); got != tc.wantStrong {
				t.Fatalf("included strong=%v, want %v", got, tc.wantStrong)
			}
		})
	}
}

func TestRankByDayUsesEachAssetTimezone(t *testing.T) {
	base := time.Date(2025, 11, 2, 4, 15, 0, 0, time.UTC)
	assets := []fullAsset{
		{AssetRow: AssetRow{ID: "a"}, created: base, tz: "America/New_York"},
		{AssetRow: AssetRow{ID: "b"}, created: base.Add(24*time.Hour + 30*time.Minute), tz: "America/New_York"},
		{AssetRow: AssetRow{ID: "c"}, created: base.Add(24*time.Hour + 31*time.Minute), tz: "Missing/Zone"},
		{AssetRow: AssetRow{ID: "d"}, created: base.Add(24*time.Hour + 32*time.Minute), tz: ""},
		{AssetRow: AssetRow{ID: "e"}},
	}
	got, err := groupRank(assets, signals{}, RankOptions{Group: "day"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 3 {
		t.Fatalf("groups = %v", got.Groups)
	}
	for i, key := range []string{"2025-11-02", "2025-11-03", "asset:e"} {
		if got.Groups[i].Key != key || len(got.Groups[i].Assets) != []int{2, 2, 1}[i] {
			t.Fatalf("group %d = %+v", i, got.Groups[i])
		}
	}
}

func BenchmarkRankByDay(b *testing.B) {
	base := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)
	assets := make([]fullAsset, 1000)
	for i := range assets {
		assets[i] = fullAsset{AssetRow: AssetRow{ID: fmt.Sprint(i)}, created: base.Add(time.Duration(i) * 10 * time.Minute), tz: "America/New_York"}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := groupRank(assets, signals{}, RankOptions{Group: "day", PerGroup: 1}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSimilarNamedZone(b *testing.B) {
	paths := similarBenchmarkFixture(b, 39, 1)
	ctx := b.Context()
	db, err := store.Open(ctx, store.Options{Path: paths.Database, Schema: Schema, SchemaVersion: SchemaVersion})
	if err != nil {
		b.Fatal(err)
	}
	_, err = db.DB().ExecContext(ctx, `update asset set timezone_name='America/New_York' where id='benchmark-00000'`)
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Close(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		result, err := Similar(ctx, paths, SimilarOptions{ID: "benchmark-00000", Limit: 30})
		if err != nil || len(result.Assets) != 30 {
			b.Fatalf("got %d matches, err=%v", len(result.Assets), err)
		}
	}
}

func TestRankByDayCapsInterleavedTimeZones(t *testing.T) {
	base := time.Date(2026, 5, 27, 1, 0, 0, 0, time.UTC)
	assets := []fullAsset{
		{AssetRow: AssetRow{ID: "first"}, created: base, tz: "UTC"},
		{AssetRow: AssetRow{ID: "west"}, created: base.Add(time.Hour), tz: "America/Los_Angeles"},
		{AssetRow: AssetRow{ID: "last"}, created: base.Add(2 * time.Hour), tz: "UTC"},
	}
	got, err := groupRank(assets, signals{}, RankOptions{Group: "day", PerGroup: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 2 || got.Groups[0].Key != "2026-05-27" || got.Groups[0].BestID != "last" ||
		len(got.Groups[0].Assets) != 1 || got.Groups[1].Key != "2026-05-26" || got.Groups[1].BestID != "west" {
		t.Fatalf("want one winner per local date in first-seen order, got %d groups: %+v", len(got.Groups), got.Groups)
	}
}

func TestRankRejectsOverflowingGap(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("every 32-bit second count fits in a duration")
	}
	if _, err := groupRank(nil, signals{}, RankOptions{Group: "time", GapSeconds: math.MaxInt}); err == nil {
		t.Fatal("accepted a gap larger than a duration")
	}
}
