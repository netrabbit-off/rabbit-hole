package utils

import (
	"encoding/json"
	"log"
	"os"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

var StateFile = "recommender_state.json"

func GetState() (models.RecommendationState, error) {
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

		return state, err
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

		return state, err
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

	return state, nil
}

func SaveState(state models.RecommendationState) (int, error) {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		log.Printf(
			"recommendations: failed to encode state: %v",
			err,
		)

		return 0, err
	}

	temp := StateFile + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		log.Printf(
			"recommendations: failed to write temporary state: %v",
			err,
		)
		return 0, err
	}

	if err := os.Rename(temp, StateFile); err != nil {
		log.Printf(
			"recommendations: failed to replace state file: %v",
			err,
		)
		return 0, err
	}

	return len(data), nil
}
