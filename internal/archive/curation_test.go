package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openclaw/crawlkit/store"
)

func TestQualityComparatorUsesMedianImputation(t *testing.T) {
	landscape := fullAsset{AssetRow: AssetRow{ID: "landscape"}, created: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	portrait := fullAsset{AssetRow: AssetRow{ID: "portrait"}, created: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := signals{faces: map[string][]faceSignal{}, aesthetic: map[string]sql.NullFloat64{}, focus: map[string]sql.NullFloat64{}}
	s.aesthetic[landscape.ID] = sql.NullFloat64{Float64: .9, Valid: true}
	s.aesthetic[portrait.ID] = sql.NullFloat64{Float64: .1, Valid: true}
	s.faces[portrait.ID] = []faceSignal{{quality: sql.NullFloat64{Float64: .9, Valid: true}}}
	s.focus[portrait.ID] = sql.NullFloat64{Float64: .9, Valid: true}
	s = s.withQualityMedians([]fullAsset{landscape, portrait})
	if got := compareQuality(landscape, portrait, s, nil); got >= 0 {
		t.Fatalf("high-aesthetic face-free landscape did not rank first: %d", got)
	}
	ranked := rankAsset(landscape, s, nil)
	score := ranked.ScoreBreakdown["quality_score"].(float64)
	if score < 1.574 || score > 1.576 || ranked.ScoreBreakdown["lowest_named_face_quality (imputed median)"] != .9 || ranked.ScoreBreakdown["sharply_focused_subject (imputed median)"] != .9 {
		t.Fatalf("median-imputed score breakdown = %#v", ranked.ScoreBreakdown)
	}
}

func TestQualityComparatorIsTransitiveAcrossMissingSignals(t *testing.T) {
	a := fullAsset{AssetRow: AssetRow{ID: "a"}}
	b := fullAsset{AssetRow: AssetRow{ID: "b"}}
	c := fullAsset{AssetRow: AssetRow{ID: "c"}}
	s := signals{faces: map[string][]faceSignal{}, aesthetic: map[string]sql.NullFloat64{}, focus: map[string]sql.NullFloat64{}}
	s.faces[a.ID] = []faceSignal{{quality: sql.NullFloat64{Float64: .9, Valid: true}}}
	s.aesthetic[a.ID] = sql.NullFloat64{Float64: .1, Valid: true}
	s.faces[b.ID] = []faceSignal{{quality: sql.NullFloat64{Float64: .1, Valid: true}}}
	s.focus[b.ID] = sql.NullFloat64{Float64: .9, Valid: true}
	s.aesthetic[c.ID] = sql.NullFloat64{Float64: .9, Valid: true}
	s.focus[c.ID] = sql.NullFloat64{Float64: .1, Valid: true}
	s = s.withQualityMedians([]fullAsset{a, b, c})
	want := []string{"c", "b", "a"}
	for _, permutation := range [][]fullAsset{{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}} {
		sortAssets(permutation, s, nil, true)
		got := []string{permutation[0].ID, permutation[1].ID, permutation[2].ID}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("quality order = %#v, want %#v", got, want)
		}
	}
}

func TestQualityComparatorUsesKeysInOrder(t *testing.T) {
	a := fullAsset{AssetRow: AssetRow{ID: "a"}}
	b := fullAsset{AssetRow: AssetRow{ID: "b"}}
	s := signals{faces: map[string][]faceSignal{}, aesthetic: map[string]sql.NullFloat64{}, focus: map[string]sql.NullFloat64{}}
	s.faces[a.ID] = []faceSignal{{label: "A", closed: sql.NullInt64{Valid: true}}, {quality: sql.NullFloat64{Float64: .2, Valid: true}}}
	s.faces[b.ID] = []faceSignal{{label: "A", closed: sql.NullInt64{Int64: 1, Valid: true}}, {quality: sql.NullFloat64{Float64: .9, Valid: true}}}
	s = s.withQualityMedians([]fullAsset{a, b})
	if got := compareQuality(a, b, s, []string{"A"}); got >= 0 {
		t.Fatalf("requested person key = %d, want a first", got)
	}
	if got := compareQuality(a, b, s, nil); got >= 0 {
		t.Fatalf("eyes-closed key = %d, want a first", got)
	}
	s.faces[b.ID][0].closed = sql.NullInt64{Valid: true}
	s = s.withQualityMedians([]fullAsset{a, b})
	if got := compareQuality(a, b, s, nil); got <= 0 {
		t.Fatalf("quality score = %d, want b first", got)
	}
	s.faces = map[string][]faceSignal{}
	s.aesthetic[a.ID] = sql.NullFloat64{Float64: .1, Valid: true}
	s.aesthetic[b.ID] = sql.NullFloat64{Float64: .9, Valid: true}
	s = s.withQualityMedians([]fullAsset{a, b})
	if got := compareQuality(a, b, s, nil); got <= 0 {
		t.Fatalf("aesthetic contribution = %d, want b first", got)
	}
	s.aesthetic = map[string]sql.NullFloat64{}
	s.focus[a.ID] = sql.NullFloat64{Float64: .1, Valid: true}
	s.focus[b.ID] = sql.NullFloat64{Float64: .9, Valid: true}
	s = s.withQualityMedians([]fullAsset{a, b})
	if got := compareQuality(a, b, s, nil); got <= 0 {
		t.Fatalf("focus contribution = %d, want b first", got)
	}
}

func TestOpenRequestedRequiresKnownOpenEyes(t *testing.T) {
	faces := []faceSignal{
		{label: "open", closed: sql.NullInt64{Int64: 0, Valid: true}},
		{label: "closed", closed: sql.NullInt64{Int64: 1, Valid: true}},
		{label: "unknown", closed: sql.NullInt64{}},
	}
	if got := openRequested(faces, []string{"open", "closed", "unknown"}); got != 1 {
		t.Fatalf("openRequested = %d, want only the known-open face", got)
	}
}

func TestCurationDateAndPercentile(t *testing.T) {
	from, err := parseDate("2025-02-03", false)
	if err != nil || !from.Valid || from.Time.Hour() != 0 {
		t.Fatalf("date parse: %#v, %v", from, err)
	}
	to, err := parseDate("2025-02-03", true)
	if err != nil || to.Time.Hour() != 23 {
		t.Fatalf("inclusive date parse: %#v, %v", to, err)
	}
	if got := percentile([]float64{4, 1, 3, 2}, .25); got != 1 {
		t.Fatalf("p25 = %v, want 1", got)
	}
}

func TestCurationDurationAndScreenshotSubtype(t *testing.T) {
	for _, input := range []string{"-1d", "1.5d", "-2h", "106752d", "213504d", "9223372036854775807d"} {
		if _, err := parseDuration(input); err == nil {
			t.Errorf("parseDuration(%q) accepted invalid duration", input)
		}
	}
	for _, tc := range []struct {
		input string
		want  time.Duration
	}{
		{"", 30 * 24 * time.Hour},
		{"0d", 0},
		{"2d", 48 * time.Hour},
		{"106751d", 106751 * 24 * time.Hour},
	} {
		if got, err := parseDuration(tc.input); err != nil || got != tc.want {
			t.Fatalf("parseDuration(%q) = %v, %v; want %v", tc.input, got, err, tc.want)
		}
	}
	if !isScreenshotSubtype("4") || isScreenshotSubtype("16") {
		t.Fatal("screenshot subtype must be bit 2, not portrait bit 4")
	}
	if !isScreenshotSubtype("kind_subtype:10") || isScreenshotSubtype("kind_subtype:100") || isScreenshotSubtype("kind_subtype:101") {
		t.Fatal("SQLite screenshot subtype must match 10 exactly")
	}
}

func TestDuplicateGroupsBuildsDeterministicConnectedComponents(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)
	db, err := store.Open(ctx, store.Options{Path: paths.Database, Schema: Schema, SchemaVersion: SchemaVersion})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	execTestSQL(t, db.DB(), `insert into source_library values ('duplicate-library', '/fixture', 'snapshot', '2025-01-01T00:00:00Z', 'test', '{}')`)
	for _, id := range []string{"a", "b", "c", "singleton", "x", "y"} {
		execTestSQL(t, db.DB(), `insert into asset(id,local_identifier,media_type,media_subtypes,creation_date,modification_date,added_date,timezone_name,width,height,duration_seconds,favorite,hidden,burst_identifier,represents_burst,source_library_id,metadata_json) values(?,?,'image','0','2025-01-01T00:00:00Z','','','UTC',100,100,0,0,0,'',0,'duplicate-library','{}')`, id, id+"-local")
	}
	duplicateObservation := func(id, value string) {
		execTestSQL(t, db.DB(), `insert into model_observation values(?,?,'apple_duplicate','',?,1,'fixture','fixture','fixture',?)`, "duplicate-"+id, id, value, "evidence-"+id)
	}
	duplicateObservation("a", `{"metadata_group":"apple"}`)
	duplicateObservation("b", `{"metadata_group":"apple","perceptual_group":"perceptual"}`)
	duplicateObservation("c", `{"perceptual_group":"perceptual"}`)
	resource := func(id, hash string) {
		execTestSQL(t, db.DB(), `insert into asset_resource(id,asset_id,source_identifier,resource_type,uti,original_filename,local_path,file_size,sha256,available_locally,needs_download) values(?,?,?,'original','public.jpeg','fixture.jpg','/tmp/fixture.jpg',1,?,0,0)`, "resource-"+id, id, "source-"+id, hash)
	}
	resource("a", "a-unique")
	resource("singleton", "singleton-unique")
	resource("x", "shared-hash")
	resource("y", "shared-hash")
	duplicateObservation("singleton", `{"metadata_group":0,"perceptual_group":-1}`)
	duplicateObservation("x", `{"metadata_group":0,"perceptual_group":-1}`)
	for _, kind := range []string{"thumbnail", "local_derivative", "adjustment_data", "paired_video", "internal_resource:99"} {
		execTestSQL(t, db.DB(), `insert into asset_resource(id,asset_id,source_identifier,resource_type,uti,original_filename,local_path,file_size,sha256,available_locally,needs_download) values(?,'singleton',?,?,'public.data','synthetic','','1','a-unique',0,0)`, "aux-"+kind, "aux-"+kind, kind)
	}

	assets, err := loadAssets(ctx, db.DB())
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"a", "b", "c"}, {"x", "y"}}
	for run := 0; run < 20; run++ {
		groups, err := duplicateGroups(ctx, db.DB(), assets)
		if err != nil {
			t.Fatal(err)
		}
		got := make([][]string, len(groups))
		for i, group := range groups {
			for _, asset := range group {
				got[i] = append(got[i], asset.ID)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("run %d duplicate groups = %#v, want %#v", run, got, want)
		}
	}
}

func TestCurationQueriesEndToEnd(t *testing.T) {
	ctx, paths := context.Background(), curationFixture(t)
	t.Run("people", func(t *testing.T) {
		got, err := People(ctx, paths)
		if err != nil {
			t.Fatal(err)
		}
		want := []Person{
			{Label: "Casey", PersonUUID: "uuid-Casey", Kind: "person", FaceCount: 7, AssetCount: 6},
			{Label: "Alex", PersonUUID: "uuid-Alex", Kind: "person", FaceCount: 5, AssetCount: 5},
			{Label: "Avery", PersonUUID: "uuid-Avery", Kind: "unknown", FaceCount: 4, AssetCount: 4},
			{Label: "Sam", PersonUUID: "uuid-Sam", Kind: "pet", FaceCount: 4, AssetCount: 4},
		}
		if !reflect.DeepEqual(got.People, want) {
			t.Fatalf("people = %#v, want %#v", got.People, want)
		}
	})
	t.Run("find", func(t *testing.T) {
		got, err := Find(ctx, paths, FindOptions{People: []string{"Alex", "Sam"}, From: "2025-01-10", To: "2025-01-10", Place: "central park", Rank: "quality", Limit: 20})
		if err != nil || !sameIDs(got.Assets, "find-both", "find-end") {
			t.Fatalf("date, people, place, default media, hidden, and quality = %#v, %v", got, err)
		}
		got, err = Find(ctx, paths, FindOptions{People: []string{"Alex", "Sam"}, From: "2025-01-10T12:00:00Z", To: "2025-01-10T12:00:00Z", Limit: 20})
		if err != nil || !sameIDs(got.Assets, "find-both") {
			t.Fatalf("RFC3339 bounds = %#v, %v", got, err)
		}
		got, err = Find(ctx, paths, FindOptions{People: []string{"Alex", "Sam"}, From: "2025-01-10", To: "2025-01-10", Media: "any", IncludeHidden: true, Limit: 20})
		if err != nil || !sameIDs(got.Assets, "find-end", "find-both", "find-hidden", "find-video") {
			t.Fatalf("media any and hidden = %#v, %v", got, err)
		}
	})
	t.Run("rank", func(t *testing.T) {
		ids := writeTestList(t, paths.DataDir, "rank.txt", "landscape", "face-low", "burst-closed", "burst-open", "time-one", "time-two", "day-before", "day-after")
		qualityIDs := writeTestList(t, paths.DataDir, "quality-rank.txt", "landscape", "face-low")
		got, err := Rank(ctx, paths, RankOptions{IDsFile: qualityIDs})
		if err != nil || got.Groups[0].BestID != "landscape" || !containsText(got.Groups[0].Assets[0].Reasons, "overall aesthetic 0.90") {
			t.Fatalf("quality rank without people = %#v, %v", got, err)
		}
		got, err = Rank(ctx, paths, RankOptions{IDsFile: ids, Group: "burst"})
		burst := rankGroup(got, "burst-a")
		if err != nil || burst.BestID != "burst-open" || len(burst.Assets) != 2 || !containsText(burst.Assets[0].Reasons, "overall aesthetic 0.50") || !containsText(burst.Assets[1].Reasons, "1 named face have eyes closed") {
			t.Fatalf("burst rank = %#v, %v", got, err)
		}
		got, err = Rank(ctx, paths, RankOptions{IDsFile: ids, Group: "burst", PerGroup: 1})
		burst = rankGroup(got, "burst-a")
		if err != nil || len(burst.Assets) != 1 || burst.Assets[0].ID != "burst-open" || burst.BestID != "burst-open" {
			t.Fatalf("per-group trim = %#v, %v", got, err)
		}
		type groupResult struct {
			key, bestID string
			assetIDs    []string
		}
		for _, tc := range []struct {
			group string
			want  []groupResult
		}{
			{"time", []groupResult{
				{"2025-01-11T10:00:00Z", "landscape", []string{"landscape", "face-low"}},
				{"2025-01-12T10:00:00Z", "burst-open", []string{"burst-open", "burst-closed"}},
				{"2025-01-13T10:00:00Z", "time-one", []string{"time-one"}},
				{"2025-01-13T10:10:00Z", "time-two", []string{"time-two"}},
				{"2025-01-14T22:30:00Z", "day-before", []string{"day-before"}},
				{"2025-01-14T23:30:00Z", "day-after", []string{"day-after"}},
			}},
			{"day", []groupResult{
				{"2025-01-11", "landscape", []string{"landscape", "face-low"}},
				{"2025-01-12", "burst-open", []string{"burst-open", "burst-closed"}},
				{"2025-01-13", "time-two", []string{"time-two", "time-one"}},
				{"2025-01-14", "day-before", []string{"day-before"}},
				{"2025-01-15", "day-after", []string{"day-after"}},
			}},
		} {
			t.Run(tc.group, func(t *testing.T) {
				result, err := Rank(ctx, paths, RankOptions{IDsFile: ids, Group: tc.group, GapSeconds: 90})
				if err != nil {
					t.Fatal(err)
				}
				groups := make([]groupResult, len(result.Groups))
				for i, group := range result.Groups {
					groups[i] = groupResult{group.Key, group.BestID, make([]string, len(group.Assets))}
					for j, asset := range group.Assets {
						groups[i].assetIDs[j] = asset.ID
					}
				}
				if !reflect.DeepEqual(groups, tc.want) {
					t.Fatalf("groups = %#v, want %#v", groups, tc.want)
				}
			})
		}
	})
	t.Run("junk", func(t *testing.T) {
		shots, err := Junk(ctx, paths, JunkOptions{Kind: "screenshots", OlderThan: "30d"})
		if err != nil || !sameCandidateIDs(shots.Candidates, "shot-old") {
			t.Fatalf("screenshots = %#v, %v", shots, err)
		}
		blurry, err := Junk(ctx, paths, JunkOptions{Kind: "blurry"})
		if err != nil || !sameCandidateIDs(blurry.Candidates, "blurry-low") || blurry.Percentiles["media_blurriness_max"] != .3 {
			t.Fatalf("blurry = %#v, %v", blurry, err)
		}
		eyes, err := Junk(ctx, paths, JunkOptions{Kind: "eyes-closed"})
		if err != nil || !sameCandidateIDs(eyes.Candidates, "burst-closed", "time-closed") || eyes.Candidates[0].KeepInstead != "burst-open" || eyes.Candidates[1].KeepInstead != "time-open" {
			t.Fatalf("eyes closed = %#v, %v", eyes, err)
		}
		dups, err := Junk(ctx, paths, JunkOptions{Kind: "duplicates"})
		if err != nil || !sameCandidateIDs(dups.Candidates, "dup-small") || dups.Candidates[0].KeepInstead != "dup-large" {
			t.Fatalf("duplicates = %#v, %v", dups, err)
		}
		limited, err := Junk(ctx, paths, JunkOptions{Kind: "all", Limit: 1})
		if err != nil || len(limited.Candidates) != 1 {
			t.Fatalf("limit = %#v, %v", limited, err)
		}
	})
	t.Run("exclude", func(t *testing.T) {
		exclude := writeTestList(t, paths.DataDir, "exclude.txt", "shot-old", "blurry-local/L0/001")
		found, err := Find(ctx, paths, FindOptions{ExcludeIDsFile: exclude, Limit: 100})
		if err != nil || hasID(found.Assets, "shot-old") || hasID(found.Assets, "blurry-low") {
			t.Fatalf("find exclusions = %#v, %v", found, err)
		}
		ids := writeTestList(t, paths.DataDir, "excluded-rank.txt", "shot-old", "blurry-local/L0/001")
		ranked, err := Rank(ctx, paths, RankOptions{IDsFile: ids, ExcludeIDsFile: exclude})
		if err != nil || len(ranked.Groups) != 0 {
			t.Fatalf("rank exclusions = %#v, %v", ranked, err)
		}
		junk, err := Junk(ctx, paths, JunkOptions{Kind: "all", ExcludeIDsFile: exclude, Limit: 100})
		if err != nil || hasCandidateID(junk.Candidates, "shot-old") || hasCandidateID(junk.Candidates, "blurry-low") {
			t.Fatalf("junk exclusions = %#v, %v", junk, err)
		}
	})
}

func TestRankExplicitIDSelectionBeyondSQLLimit(t *testing.T) {
	paths := curationFixture(t)
	empty := writeTestList(t, paths.DataDir, "empty.txt")
	result, err := Rank(t.Context(), paths, RankOptions{IDsFile: empty})
	if err != nil || len(result.Groups) != 0 {
		t.Fatalf("empty selection = %+v, %v", result, err)
	}
	var filler []string
	for i := range maxSQLIdentifierFilters + 1 {
		filler = append(filler, fmt.Sprintf("absent-%d", i))
	}
	ids := writeTestList(t, paths.DataDir, "selected.txt", append(filler, "landscape", "blurry-low")...)
	excluded := writeTestList(t, paths.DataDir, "excluded.txt", append(filler, "blurry-local/L0/001")...)
	result, err = Rank(t.Context(), paths, RankOptions{IDsFile: ids, FindOptions: FindOptions{ExcludeIDsFile: excluded}})
	if err != nil || len(result.Groups) != 1 || len(result.Groups[0].Assets) != 1 || result.Groups[0].BestID != "landscape" {
		t.Fatalf("large selection = %+v, %v", result, err)
	}
}

func TestCurationCommandsKeepUnknownCreationDates(t *testing.T) {
	ctx, paths := context.Background(), curationFixture(t)
	found, err := Find(ctx, paths, FindOptions{Limit: 100})
	if err != nil || len(found.Assets) == 0 || found.Assets[len(found.Assets)-1].ID != "undated" {
		t.Fatalf("find unknown-date ordering = %#v, %v", found, err)
	}
	bounded, err := Find(ctx, paths, FindOptions{From: "2019-01-01", Limit: 100})
	if err != nil || hasID(bounded.Assets, "undated") {
		t.Fatalf("date-bounded find included unknown date = %#v, %v", bounded, err)
	}
	ids := writeTestList(t, paths.DataDir, "undated-rank.txt", "time-one", "undated")
	for _, group := range []string{"none", "burst", "time", "day"} {
		ranked, err := Rank(ctx, paths, RankOptions{IDsFile: ids, Group: group})
		if err != nil {
			t.Fatalf("rank group %s: %v", group, err)
		}
		if (group == "time" || group == "day") && (len(ranked.Groups) != 2 || ranked.Groups[1].Key != "asset:undated") {
			t.Fatalf("rank group %s merged or reordered unknown date = %#v", group, ranked.Groups)
		}
	}
	shots, err := Junk(ctx, paths, JunkOptions{Kind: "screenshots", OlderThan: "1d", Limit: 100})
	if err != nil || hasCandidateID(shots.Candidates, "undated") {
		t.Fatalf("junk treated unknown date as old = %#v, %v", shots, err)
	}
	if got := parseAssetCreationDate("not-a-date"); !got.IsZero() {
		t.Fatalf("malformed creation date = %v, want unknown", got)
	}
}

func curationFixture(t *testing.T) Paths {
	t.Helper()
	paths := testPaths(t)
	db, err := store.Open(context.Background(), store.Options{Path: paths.Database, Schema: Schema, SchemaVersion: SchemaVersion})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	execTestSQL(t, db.DB(), `insert into source_library values ('fixture-library', '/fixture', 'snapshot', '2025-01-01T00:00:00Z', 'test', '{}')`)
	add := func(id, local, media, created, tz, burst, subtype string, hidden, favorite, width, height int, aesthetic, focus *float64) {
		execTestSQL(t, db.DB(), `insert into asset(id,local_identifier,media_type,media_subtypes,creation_date,modification_date,added_date,timezone_name,width,height,duration_seconds,favorite,hidden,burst_identifier,represents_burst,source_library_id,metadata_json) values(?,?,?,?,?,'','',?,?,?,0,?,?,?,0,'fixture-library','{}')`, id, local, media, subtype, created, tz, width, height, favorite, hidden, burst)
		if aesthetic == nil && focus == nil {
			return
		}
		values := map[string]float64{}
		if aesthetic != nil {
			values["overall_aesthetic"] = *aesthetic
		}
		if focus != nil {
			values["sharply_focused_subject"] = *focus
		}
		body, e := json.Marshal(values)
		if e != nil {
			t.Fatal(e)
		}
		execTestSQL(t, db.DB(), `insert into model_observation values(?,?,'apple_quality_scores','',?,1,'fixture','fixture','fixture',?)`, "quality-"+id, id, string(body), "evidence-quality-"+id)
	}
	face := func(id, label, kind string, quality float64, closed int) {
		execTestSQL(t, db.DB(), `insert into face_observation(id,asset_id,face_local_id,person_label,person_uuid,person_kind,confidence,quality,blur_score,eyes_closed,smile,bounding_box_json,source,evidence_id) values(?,?,?,?,?,?,1,?,null,?,null,'{}',?,?)`, "face-"+id+"-"+label, id, label, label, "uuid-"+label, kind, quality, closed, photosLibraryDBFaceSource, "evidence-face-"+id+"-"+label)
	}
	venue := func(id, label string) {
		execTestSQL(t, db.DB(), `insert into visual_observation values(?,?,'apple_venue',?,1,'{}','fixture','fixture',?)`, "venue-"+id, id, label, "evidence-venue-"+id)
	}
	dup := func(id string) {
		execTestSQL(t, db.DB(), `insert into model_observation values(?,?,'apple_duplicate','',?,1,'fixture','fixture','fixture',?)`, "duplicate-"+id, id, `{"perceptual_group":"fixture-duplicates"}`, "evidence-duplicate-"+id)
	}
	low, mid, high := .1, .5, .9
	add("find-both", "find-both-local", "image", "2025-01-10T12:00:00Z", "UTC", "", "0", 0, 0, 100, 100, &high, nil)
	add("find-end", "find-end-local", "image", "2025-01-10T23:59:59Z", "UTC", "", "0", 0, 0, 100, 100, &mid, nil)
	add("find-alex", "find-alex-local", "image", "2025-01-10T12:00:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	add("find-video", "find-video-local", "video", "2025-01-10T12:00:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	add("find-hidden", "find-hidden-local", "image", "2025-01-10T12:00:00Z", "UTC", "", "0", 1, 0, 100, 100, nil, nil)
	for _, id := range []string{"find-both", "find-end", "find-video", "find-hidden"} {
		face(id, "Alex", "person", .8, 0)
		face(id, "Sam", "pet", .7, 0)
	}
	face("find-alex", "Alex", "person", .8, 0)
	venue("find-both", "Central Park")
	venue("find-end", "CENTRAL PARK")
	add("landscape", "landscape-local", "image", "2025-01-11T10:00:00Z", "UTC", "", "0", 0, 0, 500, 400, &high, nil)
	add("face-low", "face-low-local", "image", "2025-01-11T10:01:00Z", "UTC", "", "0", 0, 0, 500, 400, &low, nil)
	face("face-low", "Casey", "person", .3, 0)
	// Two detections in one image distinguish face counts from asset counts.
	execTestSQL(t, db.DB(), `insert into face_observation(
id,asset_id,face_local_id,person_label,person_uuid,person_kind,confidence,quality,eyes_closed,bounding_box_json,source,evidence_id)
select 'second-casey-face',asset_id,'second-casey-face',person_label,person_uuid,person_kind,confidence,quality,eyes_closed,bounding_box_json,source,evidence_id
from face_observation where id = 'face-face-low-Casey'`)
	add("burst-closed", "burst-closed-local", "image", "2025-01-12T10:00:00Z", "UTC", "burst-a", "0", 0, 0, 500, 400, &mid, nil)
	add("burst-open", "burst-open-local", "image", "2025-01-12T10:00:01Z", "UTC", "burst-a", "0", 0, 0, 500, 400, &mid, nil)
	face("burst-closed", "Casey", "person", .8, 1)
	face("burst-open", "Casey", "person", .8, 0)
	add("time-one", "time-one-local", "image", "2025-01-13T10:00:00Z", "UTC", "", "0", 0, 0, 500, 400, nil, nil)
	add("time-two", "time-two-local", "image", "2025-01-13T10:10:00Z", "UTC", "", "0", 0, 0, 500, 400, nil, nil)
	add("day-before", "day-before-local", "image", "2025-01-14T22:30:00Z", "Europe/Madrid", "", "0", 0, 0, 500, 400, nil, nil)
	add("day-after", "day-after-local", "image", "2025-01-14T23:30:00Z", "Europe/Madrid", "", "0", 0, 0, 500, 400, nil, nil)
	for _, id := range []string{"time-one", "time-two", "day-before", "day-after"} {
		face(id, "Avery", "unknown", .7, 0)
	}
	add("shot-old", "shot-old-local", "image", "2020-01-01T00:00:00Z", "UTC", "", "4", 0, 0, 100, 100, nil, nil)
	// A tombstoned asset keeps its face rows; people must not count them.
	add("deleted-face", "deleted-face-local", "image", "2020-01-02T00:00:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	execTestSQL(t, db.DB(), `update asset set deleted_at = '2025-01-01T00:00:00Z', deletion_source = 'test', deletion_reason = 'test' where id = 'deleted-face'`)
	face("deleted-face", "Deleted Only", "person", .9, 0)
	add("shot-portrait", "shot-portrait-local", "image", "2020-01-01T00:00:00Z", "UTC", "", "16", 0, 0, 100, 100, nil, nil)
	add("shot-favorite", "shot-favorite-local", "image", "2020-01-01T00:00:00Z", "UTC", "", "4", 0, 1, 100, 100, nil, nil)
	add("shot-recent", "shot-recent-local", "image", "2099-01-01T00:00:00Z", "UTC", "", "4", 0, 0, 100, 100, nil, nil)
	add("undated", "undated-local", "image", "", "UTC", "", "4", 0, 0, 100, 100, nil, nil)
	add("blurry-low", "blurry-local/L0/001", "image", "2025-02-01T00:00:00Z", "UTC", "", "0", 0, 0, 100, 100, &low, &low)
	add("dull-sharp", "dull-sharp-local", "image", "2025-02-01T01:00:00Z", "UTC", "", "0", 0, 0, 100, 100, &low, &low)
	blurriness := func(id string, value float64) {
		execTestSQL(t, db.DB(), `update model_observation set value_json = json_set(value_json, '$.media_blurriness', ?) where id = ?`, value, "quality-"+id)
	}
	blurriness("blurry-low", 0.1)
	blurriness("dull-sharp", 0.95)
	add("time-closed", "time-closed-local", "image", "2025-02-02T00:00:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	add("time-open", "time-open-local", "image", "2025-02-02T00:01:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	add("closed-alone", "closed-alone-local", "image", "2025-02-03T00:00:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	face("time-closed", "Casey", "person", .8, 1)
	face("time-open", "Casey", "person", .8, 0)
	face("closed-alone", "Casey", "person", .8, 1)
	add("dup-small", "dup-small-local", "image", "2025-03-01T00:00:00Z", "UTC", "", "0", 0, 0, 100, 100, nil, nil)
	add("dup-large", "dup-large-local", "image", "2025-03-01T00:00:01Z", "UTC", "", "0", 0, 0, 200, 200, nil, nil)
	dup("dup-small")
	dup("dup-large")
	return paths
}

func writeTestList(t *testing.T, dir, name string, ids ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(ids, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
func sameIDs(as []AssetRow, ids ...string) bool {
	if len(as) != len(ids) {
		return false
	}
	for i, id := range ids {
		if as[i].ID != id {
			return false
		}
	}
	return true
}
func sameCandidateIDs(as []JunkCandidate, ids ...string) bool {
	if len(as) != len(ids) {
		return false
	}
	for i, id := range ids {
		if as[i].ID != id {
			return false
		}
	}
	return true
}
func hasID(as []AssetRow, id string) bool {
	for _, a := range as {
		if a.ID == id {
			return true
		}
	}
	return false
}
func hasCandidateID(as []JunkCandidate, id string) bool {
	for _, a := range as {
		if a.ID == id {
			return true
		}
	}
	return false
}
func containsText(as []string, want string) bool {
	for _, a := range as {
		if a == want {
			return true
		}
	}
	return false
}
func rankGroup(result RankResult, key string) RankGroup {
	for _, group := range result.Groups {
		if group.Key == key {
			return group
		}
	}
	return RankGroup{}
}

func TestSearchPersonLabelsDoNotMaskDetectedEyeState(t *testing.T) {
	ctx := context.Background()
	paths := curationFixture(t)
	writer, err := openArchiveStore(ctx, paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	for _, id := range []string{"burst-open", "burst-closed"} {
		execTestSQL(t, writer.DB(), `insert into face_observation(id,asset_id,face_local_id,person_label,confidence,bounding_box_json,source,evidence_id) values(?,?,?,'Alex',1,'{}',?,'search-evidence')`, "search-"+id, id, "search-"+id, photosSearchIndexSource)
	}
	for _, mode := range []string{"curation", "similar"} {
		t.Run(mode, func(t *testing.T) {
			var got signals
			var err error
			if mode == "curation" {
				got, err = loadSignals(ctx, writer.DB())
			} else {
				got, err = loadSelectedSignals(ctx, writer.DB(), similarSelection([]string{"burst-open", "burst-closed"}))
			}
			if err != nil {
				t.Fatal(err)
			}
			if !allOpen(got.faces["burst-open"]) || !allClosed(got.faces["burst-closed"]) {
				t.Fatalf("search labels masked eyes: %#v", got.faces)
			}
		})
	}
}

func TestClosedEyeReplacementPreservesNamedPeople(t *testing.T) {
	for _, burst := range []string{"burst", ""} {
		t.Run("burst="+burst, func(t *testing.T) {
			created := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			assets := []fullAsset{
				{AssetRow: AssetRow{ID: "closed", MediaType: "image"}, created: created, burst: burst},
				{AssetRow: AssetRow{ID: "different", MediaType: "image"}, created: created.Add(time.Second), burst: burst},
			}
			s := signals{faces: map[string][]faceSignal{
				"closed":    {{label: "Alex", closed: sql.NullInt64{Int64: 1, Valid: true}}},
				"different": {{label: "Bob", closed: sql.NullInt64{Valid: true}}},
			}}
			if got := closedEyeSiblings(assets, s); len(got) != 0 {
				t.Fatalf("different person offered as replacement: %#v", got)
			}
			assets = append(assets, fullAsset{AssetRow: AssetRow{ID: "same", MediaType: "image"}, created: created.Add(2 * time.Second), burst: burst})
			s.faces["same"] = []faceSignal{{label: " alex ", closed: sql.NullInt64{Valid: true}}}
			if got := closedEyeSiblings(assets, s); len(got) != 1 || got[0].open.ID != "same" {
				t.Fatalf("matching replacement = %#v", got)
			}
		})
	}
}
