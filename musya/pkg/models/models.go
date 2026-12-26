package models

import "time"

// Track — доменная модель трека (уходит на Android).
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

// Playlist — описание плейлиста (без треков).
type Playlist struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	ArtworkURL string `json:"artworkUrl,omitempty"`
}

// Artwork — обложка (байты + MIME). В JSON не сериализуется.
type Artwork struct {
	Data     []byte
	MIMEType string
}

// AudioTrack — трек + его сырой акустический вектор.
// Внутренняя модель Recommender.
type AudioTrack struct {
	Track  Track
	Vector []float64
}

// PlaybackRecord — одна запись истории прослушивания.
type PlaybackRecord struct {
	Event string    `json:"event"`
	At    time.Time `json:"at"`
}

// FeedbackRequest — тело PUT /v1/me/tracks/{id}/feedback.
type FeedbackRequest struct {
	Value string `json:"value"`
}

// PlaybackEventRequest — тело POST /v1/me/tracks/{id}/playback-events.
type PlaybackEventRequest struct {
	Event      string `json:"event"`
	PositionMs int64  `json:"positionMs"`
}
