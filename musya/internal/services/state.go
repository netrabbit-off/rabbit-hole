package services

import (
	"encoding/json"
	"log"
	"os"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

func LoadRecommendationState() models.RecommendationState {
	start := time.Now()

	state := models.RecommendationState{
		Feedback: make(map[string]string),
		Playback: make(map[string][]models.PlaybackRecord),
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

		state = models.RecommendationState{
			Feedback: make(map[string]string),
			Playback: make(map[string][]models.PlaybackRecord),
			Sessions: make(map[string][]string),
			Offsets:  make(map[string]int),
		}

		return state
	}

	if state.Feedback == nil {
		state.Feedback = make(map[string]string)
	}

	if state.Playback == nil {
		state.Playback = make(map[string][]models.PlaybackRecord)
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

func SaveRecommendationState(state models.RecommendationState) error {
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
