package utils

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

func loadLibrary(libraryFile string) ([]models.LibraryTrack, error) {
	start := time.Now()

	data, err := os.ReadFile(libraryFile)
	if err != nil {
		return nil, fmt.Errorf("read library: %w", err)
	}

	var library models.LibraryFileData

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

func loadFeatures(featuresFile string) ([]models.FeatureTrack, error) {
	start := time.Now()

	data, err := os.ReadFile(featuresFile)
	if err != nil {
		return nil, fmt.Errorf("read features: %w", err)
	}

	var features models.FeatureFileData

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

func featureIsCurrent(library models.LibraryTrack, feature models.FeatureTrack) bool {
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

func LoadAudioTracks(libraryFile, featuresFile string, featureDimensions int) (map[string]models.AudioTrack, error) {
	start := time.Now()

	library, err := loadLibrary(libraryFile)
	if err != nil {
		return nil, err
	}

	features, err := loadFeatures(featuresFile)
	if err != nil {
		return nil, err
	}

	log.Printf(
		"recommendations: joining library and features: library=%d features=%d",
		len(library),
		len(features),
	)

	featureByID := make(map[string]models.FeatureTrack, len(features))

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

	result := make(map[string]models.AudioTrack)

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

		result[item.ID] = models.AudioTrack{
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
