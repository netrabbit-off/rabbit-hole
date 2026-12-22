package models

import "time"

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
