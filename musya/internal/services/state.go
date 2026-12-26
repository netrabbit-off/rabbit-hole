package services

import (
	"log"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

func LoadRecommendationState() models.RecommendationState {
	start := time.Now()

	state, _ := utils.GetState()
	log.Printf(
		"recommendations: state loaded: feedback=%d playback_tracks=%d sessions=%d duration=%s",
		len(state.Feedback.Items),
		len(state.Playback.Items),
		len(state.Sessions.Items),
		time.Since(start),
	)

	return state
}

func SaveRecommendationState(state models.RecommendationState) error {
	start := time.Now()

	dataSize, _ := utils.SaveState(state)
	log.Printf(
		"recommendations: state saved: size=%d duration=%s",
		dataSize,
		time.Since(start),
	)

	return nil
}
