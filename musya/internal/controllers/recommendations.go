package controllers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

const (
	LibraryFile  = "library.json"
	FeaturesFile = "audio_features.json"
	StateFile    = "recommender_state.json"

	BatchSize   = 50
	MaxClusters = 12
)

const featureDimensions = 51

type LibraryFileData struct {
	Tracks []LibraryTrack `json:"tracks"`
}

type LibraryTrack struct {
	ID         string `json:"id"`
	Path       string `json:"path"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	DurationMs int64  `json:"duration_ms"`
	File       struct {
		Size       int64  `json:"size"`
		ModifiedAt string `json:"modified_at"`
	} `json:"file"`
}

type FeatureFileData struct {
	Tracks []FeatureTrack `json:"tracks"`
}

type FeatureTrack struct {
	ID     string    `json:"id"`
	Path   string    `json:"path"`
	Vector []float64 `json:"vector"`
	Source struct {
		Size    int64 `json:"size"`
		MTimeNS int64 `json:"mtime_ns"`
	} `json:"source"`
}

type AudioTrack struct {
	Track  models.Track
	Vector []float64
}

type PlaybackRecord struct {
	Event string    `json:"event"`
	At    time.Time `json:"at"`
}

type RecommendationState struct {
	Feedback map[string]string           `json:"feedback"`
	Playback map[string][]PlaybackRecord `json:"playback"`
	Sessions map[string][]string         `json:"sessions"`
	Offsets  map[string]int              `json:"offsets"`
}

type Recommender struct {
	Tracks   map[string]AudioTrack
	Vectors  map[string][]float64
	Clusters map[int][]string
	Scaled   map[string][]float64
}

// ------------------------------------------------------------
// METADATA
// ------------------------------------------------------------

func cleanMetadata(value string) string {
	value = strings.TrimSpace(value)

	if strings.HasPrefix(value, "['") &&
		strings.HasSuffix(value, "']") {
		value = strings.TrimPrefix(value, "['")
		value = strings.TrimSuffix(value, "']")
	}

	if value == "['']" || value == "[]" {
		return ""
	}

	value = strings.ReplaceAll(value, "', '", ", ")
	value = strings.Trim(value, "[]'\" ")

	return strings.TrimSpace(value)
}

// ------------------------------------------------------------
// DATA LOADING
// ------------------------------------------------------------

func loadLibrary() ([]LibraryTrack, error) {
	start := time.Now()

	data, err := os.ReadFile(LibraryFile)
	if err != nil {
		return nil, fmt.Errorf("read library: %w", err)
	}

	var library LibraryFileData

	if err := json.Unmarshal(data, &library); err != nil {
		return nil, fmt.Errorf("decode library: %w", err)
	}

	log.Printf(
		"recommendations: library loaded: tracks=%d size=%d duration=%s",
		len(library.Tracks),
		len(data),
		time.Since(start),
	)

	return library.Tracks, nil
}

func loadFeatures() ([]FeatureTrack, error) {
	start := time.Now()

	data, err := os.ReadFile(FeaturesFile)
	if err != nil {
		return nil, fmt.Errorf("read features: %w", err)
	}

	var features FeatureFileData

	if err := json.Unmarshal(data, &features); err != nil {
		return nil, fmt.Errorf("decode features: %w", err)
	}

	log.Printf(
		"recommendations: features loaded: tracks=%d size=%d duration=%s",
		len(features.Tracks),
		len(data),
		time.Since(start),
	)

	return features.Tracks, nil
}

func featureIsCurrent(library LibraryTrack, feature FeatureTrack) bool {
	if library.File.Size > 0 &&
		feature.Source.Size > 0 &&
		library.File.Size != feature.Source.Size {
		return false
	}

	if library.File.ModifiedAt == "" || feature.Source.MTimeNS == 0 {
		return true
	}

	modified, err := time.Parse(time.RFC3339Nano, library.File.ModifiedAt)
	if err != nil {
		return true
	}

	difference := modified.UnixNano() - feature.Source.MTimeNS

	if difference < 0 {
		difference = -difference
	}

	// Допускаем небольшую разницу точности файловых систем.
	return difference < int64(time.Second)
}

func loadAudioTracks() (map[string]AudioTrack, error) {
	start := time.Now()

	library, err := loadLibrary()
	if err != nil {
		return nil, err
	}

	features, err := loadFeatures()
	if err != nil {
		return nil, err
	}

	log.Printf(
		"recommendations: joining library and features: library=%d features=%d",
		len(library),
		len(features),
	)

	featureByID := make(map[string]FeatureTrack, len(features))

	duplicateFeatures := 0

	for _, feature := range features {
		if _, exists := featureByID[feature.ID]; exists {
			duplicateFeatures++
		}

		featureByID[feature.ID] = feature
	}

	if duplicateFeatures > 0 {
		log.Printf(
			"recommendations: warning: duplicate feature IDs=%d",
			duplicateFeatures,
		)
	}

	result := make(map[string]AudioTrack)

	var (
		missingFeatures int
		invalidVectors  int
		staleFeatures   int
		invalidValues   int
		loadedTracks    int
	)

	for _, item := range library {
		feature, exists := featureByID[item.ID]

		if !exists {
			missingFeatures++
			continue
		}

		if len(feature.Vector) != featureDimensions {
			invalidVectors++
			continue
		}

		if !featureIsCurrent(item, feature) {
			staleFeatures++

			log.Printf(
				"recommendations: stale features: id=%s path=%s",
				item.ID,
				item.Path,
			)

			continue
		}

		track := models.Track{
			ID:         item.ID,
			Title:      cleanMetadata(item.Title),
			Artist:     cleanMetadata(item.Artist),
			Album:      cleanMetadata(item.Album),
			DurationMs: item.DurationMs,
			File:       item.Path,
		}

		if track.Title == "" {
			track.Title = strings.TrimSuffix(
				filepath.Base(item.Path),
				filepath.Ext(item.Path),
			)
		}

		if track.Artist == "" {
			track.Artist = "Unknown Artist"
		}

		vector := make([]float64, len(feature.Vector))
		valid := true

		for i, value := range feature.Vector {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				valid = false
				break
			}

			vector[i] = value
		}

		if !valid {
			invalidValues++

			log.Printf(
				"recommendations: invalid feature values: id=%s",
				item.ID,
			)

			continue
		}

		result[item.ID] = AudioTrack{
			Track:  track,
			Vector: vector,
		}

		loadedTracks++
	}

	log.Printf(
		"recommendations: library scan complete: total=%d loaded=%d missing_features=%d invalid_vectors=%d stale_features=%d invalid_values=%d duration=%s",
		len(library),
		loadedTracks,
		missingFeatures,
		invalidVectors,
		staleFeatures,
		invalidValues,
		time.Since(start),
	)

	if len(result) == 0 {
		return nil, errors.New("no tracks with valid audio features")
	}

	return result, nil
}

// ------------------------------------------------------------
// VECTOR NORMALIZATION
// ------------------------------------------------------------

func normalizeVectors(tracks map[string]AudioTrack) map[string][]float64 {
	start := time.Now()

	if len(tracks) == 0 {
		return map[string][]float64{}
	}

	means := make([]float64, featureDimensions)
	stddev := make([]float64, featureDimensions)

	for _, track := range tracks {
		if len(track.Vector) != featureDimensions {
			continue
		}

		for i, value := range track.Vector {
			means[i] += value
		}
	}

	count := float64(len(tracks))

	for i := range means {
		means[i] /= count
	}

	for _, track := range tracks {
		if len(track.Vector) != featureDimensions {
			continue
		}

		for i, value := range track.Vector {
			difference := value - means[i]
			stddev[i] += difference * difference
		}
	}

	for i := range stddev {
		stddev[i] = math.Sqrt(stddev[i] / count)

		if stddev[i] < 1e-9 {
			stddev[i] = 1
		}
	}

	result := make(map[string][]float64, len(tracks))

	for id, track := range tracks {
		if len(track.Vector) != featureDimensions {
			log.Printf(
				"recommendations: skipping vector with invalid dimensions: id=%s dimensions=%d",
				id,
				len(track.Vector),
			)
			continue
		}

		vector := make([]float64, featureDimensions)

		for i, value := range track.Vector {
			vector[i] = (value - means[i]) / stddev[i]
		}

		result[id] = vector
	}

	log.Printf(
		"recommendations: vectors normalized: tracks=%d dimensions=%d duration=%s",
		len(result),
		featureDimensions,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// DISTANCE
// ------------------------------------------------------------

func squaredDistance(a, b []float64) float64 {
	if len(a) != len(b) {
		return math.MaxFloat64
	}

	var result float64

	for i := range a {
		difference := a[i] - b[i]
		result += difference * difference
	}

	return result
}

// ------------------------------------------------------------
// CLUSTERING
// ------------------------------------------------------------

func clusterTracks(vectors map[string][]float64) map[int][]string {
	start := time.Now()

	ids := make([]string, 0, len(vectors))

	for id, vector := range vectors {
		if len(vector) != featureDimensions {
			log.Printf(
				"recommendations: skipping vector during clustering: id=%s dimensions=%d",
				id,
				len(vector),
			)
			continue
		}

		ids = append(ids, id)
	}

	sort.Strings(ids)

	if len(ids) == 0 {
		log.Printf("recommendations: clustering skipped: no vectors")
		return map[int][]string{}
	}

	if len(ids) == 1 {
		log.Printf("recommendations: clustering skipped: only one track")

		return map[int][]string{
			0: ids,
		}
	}

	k := int(math.Sqrt(float64(len(ids)) / 2))

	if k < 2 {
		k = 2
	}

	if k > MaxClusters {
		k = MaxClusters
	}

	if k > len(ids) {
		k = len(ids)
	}

	log.Printf(
		"recommendations: clustering started: tracks=%d clusters=%d",
		len(ids),
		k,
	)

	rng := rand.New(rand.NewSource(42))

	centroids := make([][]float64, k)

	// K-means++ initialization.
	centroids[0] = append(
		[]float64(nil),
		vectors[ids[rng.Intn(len(ids))]]...,
	)

	for c := 1; c < k; c++ {
		distances := make([]float64, len(ids))

		var total float64

		for i, id := range ids {
			minimum := math.MaxFloat64

			for j := 0; j < c; j++ {
				distance := squaredDistance(
					vectors[id],
					centroids[j],
				)

				if distance < minimum {
					minimum = distance
				}
			}

			distances[i] = minimum
			total += minimum
		}

		if total == 0 {
			centroids[c] = append(
				[]float64(nil),
				vectors[ids[c]]...,
			)

			continue
		}

		target := rng.Float64() * total

		var accumulated float64

		chosen := 0

		for i, distance := range distances {
			accumulated += distance

			if accumulated >= target {
				chosen = i
				break
			}
		}

		centroids[c] = append(
			[]float64(nil),
			vectors[ids[chosen]]...,
		)
	}

	// -1 гарантирует, что первая итерация назначит все треки.
	assignments := make([]int, len(ids))

	for i := range assignments {
		assignments[i] = -1
	}

	iterations := 0

	for iteration := 0; iteration < 30; iteration++ {
		iterations++

		changed := false

		for i, id := range ids {
			bestCluster := 0
			bestDistance := math.MaxFloat64

			for c := 0; c < k; c++ {
				distance := squaredDistance(
					vectors[id],
					centroids[c],
				)

				if distance < bestDistance {
					bestDistance = distance
					bestCluster = c
				}
			}

			if assignments[i] != bestCluster {
				assignments[i] = bestCluster
				changed = true
			}
		}

		sums := make([][]float64, k)
		counts := make([]int, k)

		for c := range sums {
			sums[c] = make([]float64, featureDimensions)
		}

		for i, id := range ids {
			cluster := assignments[i]

			counts[cluster]++

			for d, value := range vectors[id] {
				sums[cluster][d] += value
			}
		}

		for c := 0; c < k; c++ {
			if counts[c] == 0 {
				continue
			}

			for d := range sums[c] {
				centroids[c][d] = sums[c][d] / float64(counts[c])
			}
		}

		if !changed {
			break
		}
	}

	result := make(map[int][]string)

	for i, id := range ids {
		cluster := assignments[i]
		result[cluster] = append(result[cluster], id)
	}

	type group struct {
		ids []string
	}

	groups := make([]group, 0, len(result))

	for _, clusterIDs := range result {
		if len(clusterIDs) > 0 {
			groups = append(groups, group{
				ids: clusterIDs,
			})
		}
	}

	sort.Slice(groups, func(i, j int) bool {
		if len(groups[i].ids) == len(groups[j].ids) {
			return groups[i].ids[0] < groups[j].ids[0]
		}

		return len(groups[i].ids) > len(groups[j].ids)
	})

	renumbered := make(map[int][]string)

	for i, group := range groups {
		renumbered[i] = group.ids
	}

	log.Printf(
		"recommendations: clustering completed: tracks=%d clusters=%d iterations=%d duration=%s",
		len(ids),
		len(renumbered),
		iterations,
		time.Since(start),
	)

	for clusterID, clusterIDs := range renumbered {
		log.Printf(
			"recommendations: cluster=%d tracks=%d",
			clusterID+1,
			len(clusterIDs),
		)
	}

	return renumbered
}

// ------------------------------------------------------------
// RECOMMENDER INITIALIZATION
// ------------------------------------------------------------

func newRecommender() (*Recommender, error) {
	start := time.Now()

	log.Printf("recommendations: initialization started")

	tracks, err := loadAudioTracks()
	if err != nil {
		log.Printf(
			"recommendations: initialization failed during loading: %v",
			err,
		)

		return nil, err
	}

	scaled := normalizeVectors(tracks)

	clusters := clusterTracks(scaled)

	recommender := &Recommender{
		Tracks:   tracks,
		Vectors:  scaled,
		Clusters: clusters,
		Scaled:   scaled,
	}

	log.Printf(
		"recommendations: initialized: tracks=%d vectors=%d clusters=%d duration=%s",
		len(tracks),
		len(scaled),
		len(clusters),
		time.Since(start),
	)

	return recommender, nil
}

// ------------------------------------------------------------
// TRACK HELPERS
// ------------------------------------------------------------

func (r *Recommender) trackIDs() []string {
	result := make([]string, 0, len(r.Tracks))

	for id := range r.Tracks {
		result = append(result, id)
	}

	sort.Strings(result)

	return result
}

// ------------------------------------------------------------
// CLUSTER RANKING
// ------------------------------------------------------------

func (r *Recommender) rankedCluster(
	ids []string,
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
	start := time.Now()

	result := make([]string, 0, len(ids))

	disliked := 0

	for _, id := range ids {
		if feedback[id] == "dislike" {
			disliked++
			continue
		}

		result = append(result, id)
	}

	score := func(id string) float64 {
		value := 0.0

		if feedback[id] == "like" {
			value += 100
		}

		for _, event := range playback[id] {
			if event.Event != "play" && event.Event != "ended" {
				continue
			}

			age := time.Since(event.At).Hours() / 24

			if age < 0 {
				age = 0
			}

			value += 1 + 4*math.Exp(-age/30)
		}

		return value
	}

	sort.SliceStable(result, func(i, j int) bool {
		left := score(result[i])
		right := score(result[j])

		if left == right {
			return result[i] < result[j]
		}

		return left > right
	})

	log.Printf(
		"recommendations: cluster ranked: input=%d output=%d disliked=%d duration=%s",
		len(ids),
		len(result),
		disliked,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// REPLAY MIX
// ------------------------------------------------------------

func (r *Recommender) replayMix(
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
	start := time.Now()

	type scored struct {
		id    string
		score float64
	}

	items := make([]scored, 0)

	disliked := 0
	unplayed := 0

	for id := range r.Tracks {
		if feedback[id] == "dislike" {
			disliked++
			continue
		}

		score := 0.0

		for _, event := range playback[id] {
			if event.Event != "play" && event.Event != "ended" {
				continue
			}

			age := time.Since(event.At).Hours() / 24

			if age < 0 {
				age = 0
			}

			if age <= 30 {
				score += 1 + 4*math.Exp(-age/30)
			} else {
				score += 0.15
			}
		}

		if feedback[id] == "like" {
			score += 0.5
		}

		if score > 0 {
			items = append(items, scored{
				id:    id,
				score: score,
			})
		} else {
			unplayed++
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].score == items[j].score {
			return items[i].id < items[j].id
		}

		return items[i].score > items[j].score
	})

	result := make([]string, 0, len(items))

	for _, item := range items {
		result = append(result, item.id)
	}

	log.Printf(
		"recommendations: replay mix generated: tracks=%d output=%d disliked=%d without_score=%d duration=%s",
		len(r.Tracks),
		len(result),
		disliked,
		unplayed,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// DISCOVER MIX
// ------------------------------------------------------------

func (r *Recommender) discoverMix(
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
	start := time.Now()

	var profile []float64
	count := 0

	for id, value := range feedback {
		if value != "like" {
			continue
		}

		vector, exists := r.Vectors[id]

		if !exists {
			continue
		}

		if len(vector) != featureDimensions {
			continue
		}

		if profile == nil {
			profile = make([]float64, len(vector))
		}

		for i := range vector {
			profile[i] += vector[i]
		}

		count++
	}

	if count == 0 {
		log.Printf(
			"recommendations: discover mix skipped: no valid liked tracks",
		)

		return nil
	}

	for i := range profile {
		profile[i] /= float64(count)
	}

	type candidate struct {
		id       string
		distance float64
	}

	items := make([]candidate, 0)

	disliked := 0
	liked := 0
	played := 0

	for id, vector := range r.Vectors {
		if len(vector) != featureDimensions {
			continue
		}

		if feedback[id] == "dislike" {
			disliked++
			continue
		}

		if feedback[id] == "like" {
			liked++
			continue
		}

		// Discover ориентирован на ещё не прослушанные треки.
		if len(playback[id]) > 0 {
			played++
			continue
		}

		distance := squaredDistance(profile, vector)

		items = append(items, candidate{
			id:       id,
			distance: distance,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].distance == items[j].distance {
			return items[i].id < items[j].id
		}

		return items[i].distance < items[j].distance
	})

	result := make([]string, 0, len(items))

	for _, item := range items {
		result = append(result, item.id)
	}

	log.Printf(
		"recommendations: discover mix generated: liked_profile=%d candidates=%d excluded_liked=%d excluded_disliked=%d excluded_played=%d duration=%s",
		count,
		len(result),
		liked,
		disliked,
		played,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// SIMILAR TRACKS
// ------------------------------------------------------------

// similarTracks возвращает ID треков, похожих на trackID,
// отсортированных по акустической близости (евклидово расстояние
// по нормализованным векторам). Исключает сам трек и дизлайкнутые.
// Прослушанные НЕ исключаются.
func (r *Recommender) similarTracks(
	trackID string,
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
	start := time.Now()

	target, exists := r.Vectors[trackID]
	if !exists || len(target) != featureDimensions {
		log.Printf(
			"recommendations: similar skipped: track=%s reason=no_vector",
			trackID,
		)
		return nil
	}

	type candidate struct {
		id       string
		distance float64
	}

	items := make([]candidate, 0)

	excludedSelf := 0
	excludedDisliked := 0

	for id, vector := range r.Vectors {
		if len(vector) != featureDimensions {
			continue
		}

		if id == trackID {
			excludedSelf++
			continue
		}

		if feedback[id] == "dislike" {
			excludedDisliked++
			continue
		}

		distance := squaredDistance(target, vector)

		items = append(items, candidate{
			id:       id,
			distance: distance,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].distance == items[j].distance {
			return items[i].id < items[j].id
		}
		return items[i].distance < items[j].distance
	})

	const limit = 30

	result := make([]string, 0, limit)
	for _, item := range items {
		result = append(result, item.id)
		if len(result) >= limit {
			break
		}
	}

	log.Printf(
		"recommendations: similar generated: track=%s candidates=%d output=%d excluded_self=%d excluded_disliked=%d duration=%s",
		trackID,
		len(items),
		len(result),
		excludedSelf,
		excludedDisliked,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// STATE
// ------------------------------------------------------------

func loadRecommendationState() RecommendationState {
	start := time.Now()

	state := RecommendationState{
		Feedback: make(map[string]string),
		Playback: make(map[string][]PlaybackRecord),
		Sessions: make(map[string][]string),
		Offsets:  make(map[string]int),
	}

	data, err := os.ReadFile(StateFile)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf(
				"recommendations: failed to read state file: %v",
				err,
			)
		} else {
			log.Printf(
				"recommendations: state file not found, using empty state",
			)
		}

		return state
	}

	if err := json.Unmarshal(data, &state); err != nil {
		log.Printf(
			"recommendations: invalid state file, using empty state: %v",
			err,
		)

		state = RecommendationState{
			Feedback: make(map[string]string),
			Playback: make(map[string][]PlaybackRecord),
			Sessions: make(map[string][]string),
			Offsets:  make(map[string]int),
		}

		return state
	}

	if state.Feedback == nil {
		state.Feedback = make(map[string]string)
	}

	if state.Playback == nil {
		state.Playback = make(map[string][]PlaybackRecord)
	}

	if state.Sessions == nil {
		state.Sessions = make(map[string][]string)
	}

	if state.Offsets == nil {
		state.Offsets = make(map[string]int)
	}

	log.Printf(
		"recommendations: state loaded: feedback=%d playback_tracks=%d sessions=%d duration=%s",
		len(state.Feedback),
		len(state.Playback),
		len(state.Sessions),
		time.Since(start),
	)

	return state
}

func saveRecommendationState(state RecommendationState) error {
	start := time.Now()

	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		log.Printf(
			"recommendations: failed to encode state: %v",
			err,
		)

		return err
	}

	temp := StateFile + ".tmp"

	if err := os.WriteFile(temp, data, 0o600); err != nil {
		log.Printf(
			"recommendations: failed to write temporary state: %v",
			err,
		)

		return err
	}

	if err := os.Rename(temp, StateFile); err != nil {
		log.Printf(
			"recommendations: failed to replace state file: %v",
			err,
		)

		return err
	}

	log.Printf(
		"recommendations: state saved: size=%d duration=%s",
		len(data),
		time.Since(start),
	)

	return nil
}

// ------------------------------------------------------------
// PLAYLIST IDS
// ------------------------------------------------------------

func recommendationPlaylistID(cluster int) string {
	return "mix-" + strconv.Itoa(cluster+1)
}
