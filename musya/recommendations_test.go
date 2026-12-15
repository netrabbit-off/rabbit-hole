package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func testVector(first float64) []float64 {
	vector := make([]float64, 51)
	vector[0] = first
	return vector
}

func testRecommender(values map[string]float64) *Recommender {
	tracks := make(map[string]AudioTrack, len(values))
	vectors := make(map[string][]float64, len(values))

	for id, value := range values {
		vector := testVector(value)

		tracks[id] = AudioTrack{
			Track: Track{
				ID:    id,
				Title: id,
			},
			Vector: vector,
		}

		vectors[id] = vector
	}

	return &Recommender{
		Tracks:  tracks,
		Vectors: vectors,
		Scaled:  vectors,
	}
}

// Тесты не должны работать с настоящими файлами проекта.
func withTempWorkingDir(t *testing.T) string {
	t.Helper()

	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	temp := t.TempDir()

	if err := os.Chdir(temp); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.Chdir(original); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})

	return temp
}

func TestCleanMetadata(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"python string", "['My First Kiss']", "My First Kiss"},
		{"python artist list", "['3OH!3, Kesha']", "3OH!3, Kesha"},
		{"empty list", "[]", ""},
		{"empty string list", "['']", ""},
		{"plain string", "Radiohead", "Radiohead"},
		{"whitespace", "  Radiohead  ", "Radiohead"},
		{"multiple values", "['Artist One', 'Artist Two']", "Artist One, Artist Two"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanMetadata(tt.input)
			if got != tt.want {
				t.Errorf("cleanMetadata(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestFeatureIsCurrent(t *testing.T) {
	now := time.Now().UTC()

	library := LibraryTrack{}
	library.File.Size = 100
	library.File.ModifiedAt = now.Format(time.RFC3339Nano)

	feature := FeatureTrack{}
	feature.Source.Size = 100
	feature.Source.MTimeNS = now.UnixNano()

	if !featureIsCurrent(library, feature) {
		t.Fatal("expected matching feature to be current")
	}

	feature.Source.Size = 200
	if featureIsCurrent(library, feature) {
		t.Fatal("expected different file size to be stale")
	}

	feature.Source.Size = 100
	feature.Source.MTimeNS = now.Add(5 * time.Second).UnixNano()

	if featureIsCurrent(library, feature) {
		t.Fatal("expected old feature timestamp to be stale")
	}
}

func TestNormalizeVectors(t *testing.T) {
	tracks := map[string]AudioTrack{
		"a": {Vector: testVector(1)},
		"b": {Vector: testVector(3)},
	}

	got := normalizeVectors(tracks)

	if len(got) != 2 {
		t.Fatalf("expected 2 vectors, got %d", len(got))
	}

	if math.Abs(got["a"][0]-(-1)) > 1e-9 {
		t.Errorf("expected normalized a[0] = -1, got %f", got["a"][0])
	}

	if math.Abs(got["b"][0]-1) > 1e-9 {
		t.Errorf("expected normalized b[0] = 1, got %f", got["b"][0])
	}

	// Остальные 50 измерений одинаковы, поэтому должны стать нулевыми.
	for i := 1; i < 51; i++ {
		if got["a"][i] != 0 || got["b"][i] != 0 {
			t.Errorf("dimension %d should be zero after normalization", i)
		}
	}
}

func TestNormalizeVectorsEmpty(t *testing.T) {
	got := normalizeVectors(map[string]AudioTrack{})

	if len(got) != 0 {
		t.Fatalf("expected empty result, got %d vectors", len(got))
	}
}

func TestSquaredDistance(t *testing.T) {
	a := []float64{1, 2, 3}
	b := []float64{4, 6, 3}

	got := squaredDistance(a, b)
	want := 25.0

	if got != want {
		t.Fatalf("squaredDistance = %f, want %f", got, want)
	}
}

func TestClusterTracksEmpty(t *testing.T) {
	got := clusterTracks(map[string][]float64{})

	if len(got) != 0 {
		t.Fatalf("expected no clusters, got %d", len(got))
	}
}

func TestClusterTracksSingle(t *testing.T) {
	got := clusterTracks(map[string][]float64{
		"only": testVector(1),
	})

	if len(got) != 1 {
		t.Fatalf("expected one cluster, got %d", len(got))
	}

	if !reflect.DeepEqual(got[0], []string{"only"}) {
		t.Fatalf("unexpected cluster: %#v", got)
	}
}

func TestClusterTracksDeterministic(t *testing.T) {
	vectors := map[string][]float64{
		"a": testVector(0),
		"b": testVector(0.1),
		"c": testVector(0.2),
		"d": testVector(100),
		"e": testVector(100.1),
		"f": testVector(100.2),
		"g": testVector(200),
		"h": testVector(200.1),
	}

	first := clusterTracks(vectors)
	second := clusterTracks(vectors)

	if !reflect.DeepEqual(first, second) {
		t.Fatalf("clustering is not deterministic:\nfirst: %#v\nsecond: %#v", first, second)
	}

	seen := make(map[string]bool)

	for _, ids := range first {
		if len(ids) == 0 {
			t.Fatal("empty cluster returned")
		}

		for _, id := range ids {
			if seen[id] {
				t.Fatalf("track %q occurs in multiple clusters", id)
			}
			seen[id] = true
		}
	}

	if len(seen) != len(vectors) {
		t.Fatalf("expected %d tracks in clusters, got %d", len(vectors), len(seen))
	}
}

func TestRankedCluster(t *testing.T) {
	r := testRecommender(map[string]float64{
		"liked":     0,
		"played":    1,
		"untouched": 2,
		"disliked":  3,
	})

	now := time.Now()

	feedback := map[string]string{
		"liked":    "like",
		"disliked": "dislike",
	}

	playback := map[string][]PlaybackRecord{
		"played": {
			{Event: "play", At: now},
			{Event: "ended", At: now},
		},
	}

	got := r.rankedCluster(
		[]string{"untouched", "disliked", "played", "liked"},
		feedback,
		playback,
	)

	if len(got) != 3 {
		t.Fatalf("expected 3 tracks, got %d: %#v", len(got), got)
	}

	if got[0] != "liked" {
		t.Errorf("expected liked track first, got %q", got[0])
	}

	for _, id := range got {
		if id == "disliked" {
			t.Fatal("disliked track must be excluded")
		}
	}
}

func TestReplayMix(t *testing.T) {
	r := testRecommender(map[string]float64{
		"recent":  0,
		"old":     1,
		"liked":   2,
		"ignored": 3,
	})

	now := time.Now()

	feedback := map[string]string{
		"liked":   "like",
		"ignored": "dislike",
	}

	playback := map[string][]PlaybackRecord{
		"recent": {
			{Event: "play", At: now.Add(-time.Hour)},
		},
		"old": {
			{Event: "play", At: now.Add(-40 * 24 * time.Hour)},
		},
	}

	got := r.replayMix(feedback, playback)

	if len(got) != 3 {
		t.Fatalf("expected 3 tracks, got %d: %#v", len(got), got)
	}

	if got[0] != "recent" {
		t.Errorf("expected recent track first, got %q", got[0])
	}

	for _, id := range got {
		if id == "ignored" {
			t.Fatal("disliked track must be excluded")
		}
	}
}

func TestReplayMixEmpty(t *testing.T) {
	r := testRecommender(map[string]float64{
		"a": 1,
		"b": 2,
	})

	got := r.replayMix(nil, nil)

	if len(got) != 0 {
		t.Fatalf("expected empty replay mix, got %#v", got)
	}
}

func TestDiscoverMix(t *testing.T) {
	r := testRecommender(map[string]float64{
		"liked":     0,
		"near":      1,
		"far":       100,
		"played":    2,
		"disliked":  3,
		"otherlike": 4,
	})

	feedback := map[string]string{
		"liked":     "like",
		"disliked":  "dislike",
		"otherlike": "like",
	}

	playback := map[string][]PlaybackRecord{
		"played": {
			{Event: "play", At: time.Now()},
		},
	}

	got := r.discoverMix(feedback, playback)

	// Профиль = среднее между 0 и 4, то есть 2.
	// Но played, disliked и liked исключаются.
	if len(got) != 2 {
		t.Fatalf("expected 2 candidates, got %d: %#v", len(got), got)
	}

	if got[0] != "near" {
		t.Errorf("expected nearest candidate first, got %q", got[0])
	}

	if got[1] != "far" {
		t.Errorf("expected far candidate second, got %q", got[1])
	}
}

func TestDiscoverMixWithoutLikes(t *testing.T) {
	r := testRecommender(map[string]float64{
		"a": 1,
		"b": 2,
	})

	got := r.discoverMix(nil, nil)

	if got != nil {
		t.Fatalf("expected nil without likes, got %#v", got)
	}
}

func TestLoadAudioTracks(t *testing.T) {
	withTempWorkingDir(t)

	now := time.Now().UTC()

	library := LibraryFileData{
		Tracks: []LibraryTrack{
			{
				ID:         "valid",
				Path:       "Artist - Song.mp3",
				Title:      "['Song']",
				Artist:     "['Artist']",
				DurationMs: 120000,
			},
			{
				ID:   "missing-feature",
				Path: "missing.mp3",
			},
			{
				ID:   "invalid-vector",
				Path: "invalid.mp3",
			},
		},
	}

	features := FeatureFileData{
		Tracks: []FeatureTrack{
			{
				ID:     "valid",
				Vector: testVector(1),
			},
			{
				ID:     "invalid-vector",
				Vector: make([]float64, 50),
			},
		},
	}

	for i := range library.Tracks {
		library.Tracks[i].File.Size = 100
		library.Tracks[i].File.ModifiedAt = now.Format(time.RFC3339Nano)
	}

	for i := range features.Tracks {
		features.Tracks[i].Source.Size = 100
		features.Tracks[i].Source.MTimeNS = now.UnixNano()
	}

	writeJSON := func(name string, value any) {
		t.Helper()

		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeJSON(LibraryFile, library)
	writeJSON(FeaturesFile, features)

	got, err := loadAudioTracks()
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 {
		t.Fatalf("expected one valid track, got %d", len(got))
	}

	track, exists := got["valid"]
	if !exists {
		t.Fatal("valid track was not loaded")
	}

	if track.Track.Title != "Song" {
		t.Errorf("unexpected title: %q", track.Track.Title)
	}

	if track.Track.Artist != "Artist" {
		t.Errorf("unexpected artist: %q", track.Track.Artist)
	}

	if len(track.Vector) != 51 {
		t.Errorf("expected vector length 51, got %d", len(track.Vector))
	}
}

func TestLoadRecommendationStateMissingFile(t *testing.T) {
	withTempWorkingDir(t)

	state := loadRecommendationState()

	if state.Feedback == nil ||
		state.Playback == nil ||
		state.Sessions == nil ||
		state.Offsets == nil {
		t.Fatal("state maps must be initialized")
	}
}

func TestLoadRecommendationStateInvalidJSON(t *testing.T) {
	withTempWorkingDir(t)

	if err := os.WriteFile(StateFile, []byte("{invalid"), 0o600); err != nil {
		t.Fatal(err)
	}

	state := loadRecommendationState()

	if state.Feedback == nil ||
		state.Playback == nil ||
		state.Sessions == nil ||
		state.Offsets == nil {
		t.Fatal("state maps must be initialized after invalid JSON")
	}
}

func TestSaveAndLoadRecommendationState(t *testing.T) {
	withTempWorkingDir(t)

	now := time.Now().UTC().Truncate(time.Second)

	original := RecommendationState{
		Feedback: map[string]string{
			"track-1": "like",
		},
		Playback: map[string][]PlaybackRecord{
			"track-1": {
				{Event: "play", At: now},
			},
		},
		Sessions: map[string][]string{
			"mix-1": {"track-1", "track-2"},
		},
		Offsets: map[string]int{
			"mix-1": 1,
		},
	}

	if err := saveRecommendationState(original); err != nil {
		t.Fatal(err)
	}

	loaded := loadRecommendationState()

	if !reflect.DeepEqual(original, loaded) {
		t.Fatalf("state mismatch:\noriginal: %#v\nloaded: %#v", original, loaded)
	}

	if _, err := os.Stat(StateFile); err != nil {
		t.Fatalf("state file was not created: %v", err)
	}

	if _, err := os.Stat(filepath.Join(".", StateFile+".tmp")); !os.IsNotExist(err) {
		t.Fatal("temporary state file should not remain after save")
	}
}

func TestRecommendationPlaylistID(t *testing.T) {
	tests := []struct {
		cluster int
		want    string
	}{
		{0, "mix-1"},
		{1, "mix-2"},
		{11, "mix-12"},
	}

	for _, tt := range tests {
		got := recommendationPlaylistID(tt.cluster)
		if got != tt.want {
			t.Errorf("recommendationPlaylistID(%d) = %q, want %q", tt.cluster, got, tt.want)
		}
	}
}
