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
	Feedback map[string]FeedbackState `json:"feedback"`
	Playback map[string]PlaybackState `json:"playback"`
	Sessions map[string]SessionState  `json:"sessions"`
	Offsets  map[string]OffsetState   `json:"offsets"`
}
