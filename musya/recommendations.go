package main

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
)

const (
	LibraryFile  = "library.json"
	FeaturesFile = "audio_features.json"
	StateFile    = "recommender_state.json"

	BatchSize   = 50
	MaxClusters = 12
)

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
	Track  Track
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

func loadLibrary() ([]LibraryTrack, error) {
	data, err := os.ReadFile(LibraryFile)
	if err != nil {
		return nil, fmt.Errorf("read library: %w", err)
	}

	var library LibraryFileData
	if err := json.Unmarshal(data, &library); err != nil {
		return nil, fmt.Errorf("decode library: %w", err)
	}

	return library.Tracks, nil
}

func loadFeatures() ([]FeatureTrack, error) {
	data, err := os.ReadFile(FeaturesFile)
	if err != nil {
		return nil, fmt.Errorf("read features: %w", err)
	}

	var features FeatureFileData
	if err := json.Unmarshal(data, &features); err != nil {
		return nil, fmt.Errorf("decode features: %w", err)
	}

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
	library, err := loadLibrary()
	if err != nil {
		return nil, err
	}

	features, err := loadFeatures()
	if err != nil {
		return nil, err
	}

	featureByID := make(map[string]FeatureTrack, len(features))
	for _, feature := range features {
		featureByID[feature.ID] = feature
	}

	result := make(map[string]AudioTrack)

	for _, item := range library {
		feature, exists := featureByID[item.ID]
		if !exists {
			continue
		}

		if len(feature.Vector) != 51 {
			continue
		}

		if !featureIsCurrent(item, feature) {
			log.Printf("recommendations: stale features: %s", item.ID)
			continue
		}

		track := Track{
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
			continue
		}

		result[item.ID] = AudioTrack{
			Track:  track,
			Vector: vector,
		}
	}

	if len(result) == 0 {
		return nil, errors.New("no tracks with valid audio features")
	}

	return result, nil
}

func normalizeVectors(tracks map[string]AudioTrack) map[string][]float64 {
	const dimensions = 51

	means := make([]float64, dimensions)
	stddev := make([]float64, dimensions)

	for _, track := range tracks {
		for i, value := range track.Vector {
			means[i] += value
		}
	}

	count := float64(len(tracks))
	for i := range means {
		means[i] /= count
	}

	for _, track := range tracks {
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
		vector := make([]float64, dimensions)

		for i, value := range track.Vector {
			vector[i] = (value - means[i]) / stddev[i]
		}

		result[id] = vector
	}

	return result
}

func squaredDistance(a, b []float64) float64 {
	var result float64

	for i := range a {
		difference := a[i] - b[i]
		result += difference * difference
	}

	return result
}

func clusterTracks(vectors map[string][]float64) map[int][]string {
	ids := make([]string, 0, len(vectors))
	for id := range vectors {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	if len(ids) == 0 {
		return map[int][]string{}
	}

	if len(ids) == 1 {
		return map[int][]string{0: ids}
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

	rng := rand.New(rand.NewSource(42))

	centroids := make([][]float64, k)

	// K-means++ initialization.
	centroids[0] = append([]float64(nil), vectors[ids[rng.Intn(len(ids))]]...)

	for c := 1; c < k; c++ {
		distances := make([]float64, len(ids))
		var total float64

		for i, id := range ids {
			minimum := math.MaxFloat64

			for j := 0; j < c; j++ {
				distance := squaredDistance(vectors[id], centroids[j])
				if distance < minimum {
					minimum = distance
				}
			}

			distances[i] = minimum
			total += minimum
		}

		if total == 0 {
			centroids[c] = append([]float64(nil), vectors[ids[c]]...)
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

		centroids[c] = append([]float64(nil), vectors[ids[chosen]]...)
	}

	assignments := make([]int, len(ids))

	for iteration := 0; iteration < 30; iteration++ {
		changed := false

		for i, id := range ids {
			bestCluster := 0
			bestDistance := math.MaxFloat64

			for c := 0; c < k; c++ {
				distance := squaredDistance(vectors[id], centroids[c])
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
			sums[c] = make([]float64, 51)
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

	// Удаляем пустые кластеры и перенумеровываем по размеру.
	type group struct {
		ids []string
	}

	groups := make([]group, 0, len(result))
	for _, ids := range result {
		if len(ids) > 0 {
			groups = append(groups, group{ids: ids})
		}
	}

	sort.Slice(groups, func(i, j int) bool {
		return len(groups[i].ids) > len(groups[j].ids)
	})

	renumbered := make(map[int][]string)
	for i, group := range groups {
		renumbered[i] = group.ids
	}

	return renumbered
}

func newRecommender() (*Recommender, error) {
	tracks, err := loadAudioTracks()
	if err != nil {
		return nil, err
	}

	scaled := normalizeVectors(tracks)

	clusters := clusterTracks(scaled)

	log.Printf(
		"recommendations: loaded %d tracks into %d clusters",
		len(tracks),
		len(clusters),
	)

	return &Recommender{
		Tracks:   tracks,
		Vectors:  scaled,
		Clusters: clusters,
		Scaled:   scaled,
	}, nil
}

func (r *Recommender) trackIDs() []string {
	result := make([]string, 0, len(r.Tracks))
	for id := range r.Tracks {
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}

func (r *Recommender) rankedCluster(
	ids []string,
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
	result := make([]string, 0, len(ids))

	for _, id := range ids {
		if feedback[id] == "dislike" {
			continue
		}
		result = append(result, id)
	}

	sort.SliceStable(result, func(i, j int) bool {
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

		return score(result[i]) > score(result[j])
	})

	return result
}

func (r *Recommender) replayMix(
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
	type scored struct {
		id    string
		score float64
	}

	items := make([]scored, 0)

	for id := range r.Tracks {
		if feedback[id] == "dislike" {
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
			items = append(items, scored{id: id, score: score})
		}
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].score > items[j].score
	})

	result := make([]string, 0, len(items))
	for _, item := range items {
		result = append(result, item.id)
	}

	return result
}

func (r *Recommender) discoverMix(
	feedback map[string]string,
	playback map[string][]PlaybackRecord,
) []string {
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

		if profile == nil {
			profile = make([]float64, len(vector))
		}

		for i := range vector {
			profile[i] += vector[i]
		}
		count++
	}

	if count == 0 {
		return nil
	}

	for i := range profile {
		profile[i] /= float64(count)
	}

	type candidate struct {
		id    string
		score float64
	}

	items := make([]candidate, 0)

	for id, vector := range r.Vectors {
		if feedback[id] == "dislike" || feedback[id] == "like" {
			continue
		}

		// Discover ориентирован на ещё не прослушанные треки.
		if len(playback[id]) > 0 {
			continue
		}

		distance := squaredDistance(profile, vector)
		items = append(items, candidate{
			id:    id,
			score: distance,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].score < items[j].score
	})

	result := make([]string, 0, len(items))
	for _, item := range items {
		result = append(result, item.id)
	}

	return result
}

func loadRecommendationState() RecommendationState {
	state := RecommendationState{
		Feedback: make(map[string]string),
		Playback: make(map[string][]PlaybackRecord),
		Sessions: make(map[string][]string),
		Offsets:  make(map[string]int),
	}

	data, err := os.ReadFile(StateFile)
	if err != nil {
		return state
	}

	if err := json.Unmarshal(data, &state); err != nil {
		log.Printf("recommendations: invalid state file: %v", err)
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

	return state
}

func saveRecommendationState(state RecommendationState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}

	temp := StateFile + ".tmp"

	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}

	return os.Rename(temp, StateFile)
}

func recommendationPlaylistID(cluster int) string {
	return "mix-" + strconv.Itoa(cluster+1)
}
