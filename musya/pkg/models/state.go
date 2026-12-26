package models

// FeedbackState — лайки/дизлайки: trackID -> "like" | "dislike".
type FeedbackState struct {
	Items map[string]string `json:"items"`
}

// PlaybackState — история прослушивания: trackID -> []PlaybackRecord.
type PlaybackState struct {
	Items map[string][]PlaybackRecord `json:"items"`
}

// SessionState — кэш рекомендаций: playlistID -> []trackID.
type SessionState struct {
	Items map[string][]string `json:"items"`
}

// OffsetState — курсор пагинации: playlistID -> сколько уже выдано.
type OffsetState struct {
	Items map[string]int `json:"items"`
}

// RecommendationState — всё сохраняемое состояние рекомендательной системы.
type RecommendationState struct {
	Feedback FeedbackState `json:"feedback"`
	Playback PlaybackState `json:"playback"`
	Sessions SessionState  `json:"sessions"`
	Offsets  OffsetState   `json:"offsets"`
}
