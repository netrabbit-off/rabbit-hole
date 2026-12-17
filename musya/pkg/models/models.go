package models

type Playlist struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	ArtworkURL string `json:"artworkUrl,omitempty"`
}

type Track struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	DurationMs int64  `json:"durationMs"`
	StreamURL  string `json:"streamUrl"`
	ArtworkURL string `json:"artworkUrl,omitempty"`
	File       string `json:"-"`
}

type Artwork struct {
	Data     []byte
	MIMEType string
}

type FeedbackRequest struct {
	Value string `json:"value"`
}

type PlaybackEventRequest struct {
	Event      string `json:"event"`
	PositionMs int64  `json:"positionMs"`
}
