package models

// LibraryFileData — корень library.json.
type LibraryFileData struct {
	Tracks []LibraryTrack `json:"tracks"`
}

// LibraryTrack — трек из library.json (сырые метаданные).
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

// FeatureFileData — корень audio_features.json.
type FeatureFileData struct {
	Tracks []FeatureTrack `json:"tracks"`
}

// FeatureTrack — трек из audio_features.json (вектор + источник).
type FeatureTrack struct {
	ID     string    `json:"id"`
	Path   string    `json:"path"`
	Vector []float64 `json:"vector"`
	Source struct {
		Size    int64 `json:"size"`
		MTimeNS int64 `json:"mtime_ns"`
	} `json:"source"`
}
