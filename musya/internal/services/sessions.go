package services

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

// buildSessionLocked возвращает список ID треков для одного плейлиста.
// Чистая функция: не мутирует state, не берёт lock (вызывается под Lock).
func (s *Service) buildSessionLocked(playlistID string) []string {
	switch playlistID {
	case "liked":
		return s.buildLikedIDsLocked()

	case "replay-mix":
		return s.Recommender.replayMix(s.State.Feedback[s.UserID].Items, s.State.Playback[s.UserID].Items)

	case "discover-mix":
		return s.Recommender.discoverMix(s.State.Feedback[s.UserID].Items, s.State.Playback[s.UserID].Items)

	default:
		if strings.HasPrefix(playlistID, "mix-") {
			clusterID, err := clusterIDFromPlaylist(playlistID)
			if err != nil {
				return nil
			}
			ids, ok := s.Recommender.Clusters[clusterID]
			if !ok {
				return nil
			}
			return s.Recommender.rankedCluster(ids, s.State.Feedback[s.UserID].Items, s.State.Playback[s.UserID].Items)
		}
		return nil
	}
}

// buildLikedIDsLocked собирает ID треков, лайкнутых пользователем,
// в стабильном порядке (по ID).
func (s *Service) buildLikedIDsLocked() []string {
	likedIDs := make([]string, 0)
	for id, value := range s.State.Feedback[s.UserID].Items {
		if value == "like" {
			if _, exists := s.Recommender.Tracks[id]; exists {
				likedIDs = append(likedIDs, id)
			}
		}
	}
	sort.Strings(likedIDs)
	return likedIDs
}

func clusterIDFromPlaylist(playlistID string) (int, error) {
	// "mix-1" -> 0, "mix-2" -> 1
	var n int
	_, err := fmt.Sscanf(playlistID, "mix-%d", &n)
	if err != nil {
		return 0, err
	}
	return n - 1, nil
}

// ------------------------------------------------------------
// ENSURE / RESET / START
// ------------------------------------------------------------

// initStateMapsLocked гарантирует, что карты Sessions и Offsets не nil.
func (s *Service) initStateMapsLocked() {
	if s.State.Sessions[s.UserID].Items == nil {
		s.State.Sessions[s.UserID] = models.SessionState{Items: map[string][]string{}}
	}
	if s.State.Offsets[s.UserID].Items == nil {
		s.State.Offsets[s.UserID] = models.OffsetState{Items: map[string]int{}}
	}
}

// EnsureSessionLocked создаёт сессию для одного плейлиста, если её ещё нет.
// Возвращает true, если сессия была создана.
func (s *Service) EnsureSessionLocked(playlistID string) bool {
	if _, exists := s.State.Sessions[s.UserID].Items[playlistID]; exists {
		return false
	}
	ids := s.buildSessionLocked(playlistID)
	s.State.Sessions[s.UserID].Items[playlistID] = ids
	s.State.Offsets[s.UserID].Items[playlistID] = s.initialOffset(len(ids))
	return true
}

func (s *Service) initialOffset(n int) int {
	if n < s.BatchSize {
		return n
	}
	return s.BatchSize
}

// StartSessionLocked создаёт недостающие сессии, не сбрасывая уже существующие.
// Повторный GET /v1/playlists не сбрасывает пагинацию.
func (s *Service) StartSessionLocked() {
	start := time.Now()
	s.initStateMapsLocked()

	if len(s.State.Sessions[s.UserID].Items) == 0 {
		s.ResetSessionsLocked()
		return
	}

	added := 0
	for playlistID := range s.Playlists {
		if s.EnsureSessionLocked(playlistID) {
			added++
		}
	}

	if added > 0 {
		if err := SaveRecommendationState(s.State); err != nil {
			log.Printf("playlists: failed to save session: %v", err)
		}
		log.Printf(
			"playlists: sessions added: added=%d total=%d duration=%s",
			added, len(s.State.Sessions[s.UserID].Items), time.Since(start),
		)
	} else {
		log.Printf(
			"playlists: session already initialized: playlists=%d duration=%s",
			len(s.State.Sessions[s.UserID].Items), time.Since(start),
		)
	}
}

// ResetSessionsLocked полностью пересоздаёт сессии и сбрасывает offsets.
// ResetSessionsLocked полностью пересоздаёт сессии и сбрасывает offsets.
func (s *Service) ResetSessionsLocked() {
	start := time.Now()

	s.State.Sessions[s.UserID] = models.SessionState{
		Items: make(map[string][]string),
	}
	s.State.Offsets[s.UserID] = models.OffsetState{
		Items: make(map[string]int),
	}

	for playlistID := range s.Playlists {
		s.EnsureSessionLocked(playlistID)
	}

	if err := SaveRecommendationState(s.State); err != nil {
		log.Printf("playlists: failed to save session: %v", err)
	}

	log.Printf(
		"playlists: session generated: playlists=%d feedback=%d playback_tracks=%d duration=%s",
		len(s.State.Sessions[s.UserID].Items),
		len(s.State.Feedback[s.UserID].Items),
		len(s.State.Playback[s.UserID].Items),
		time.Since(start),
	)

	for id, tracks := range s.State.Sessions[s.UserID].Items {
		log.Printf(
			"playlists: session: id=%s tracks=%d initial_offset=%d",
			id,
			len(tracks),
			s.State.Offsets[s.UserID].Items[id],
		)
	}
}

// RebuildLikedLocked пересобирает только сессию liked (вызывается из setFeedback).
func (s *Service) RebuildLikedLocked() {
	s.initStateMapsLocked()
	ids := s.buildLikedIDsLocked()
	s.State.Sessions[s.UserID].Items["liked"] = ids
	s.State.Offsets[s.UserID].Items["liked"] = s.initialOffset(len(ids))
}

// ------------------------------------------------------------
// SESSION READ
// ------------------------------------------------------------

// SessionBatch возвращает порцию ID треков для плейлиста, начиная с offset.
// Не берёт lock — вызывается под RLock/Lock.
// Возвращает (ids, nextOffset, ok). ok=false, если сессии нет.
func (s *Service) SessionBatch(playlistID string, offset, limit int) ([]string, int, bool) {
	session, exists := s.State.Sessions[s.UserID].Items[playlistID]
	if !exists {
		return nil, 0, false
	}
	if offset >= len(session) {
		return []string{}, offset, true
	}
	end := offset + limit
	if end > len(session) {
		end = len(session)
	}
	ids := append([]string(nil), session[offset:end]...)
	return ids, end, true
}

// SessionLen возвращает длину сессии (0, если нет).
func (s *Service) SessionLen(playlistID string) int {
	return len(s.State.Sessions[s.UserID].Items[playlistID])
}

// ------------------------------------------------------------
// HANDLER HELPERS (модели)
// ------------------------------------------------------------

// PlaylistIDs возвращает все ID плейлистов в стабильном порядке.
func (s *Service) PlaylistIDs() []string {
	ids := make([]string, 0, len(s.Playlists))
	for id := range s.Playlists {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// PlaylistsSorted возвращает плейлисты в порядке: liked, replay-mix, discover-mix, mix-N.
func (s *Service) PlaylistsSorted() []models.Playlist {
	order := map[string]int{
		"liked":        0,
		"replay-mix":   1,
		"discover-mix": 2,
	}
	ids := s.PlaylistIDs()
	sort.Slice(ids, func(i, j int) bool {
		a, aExists := order[ids[i]]
		b, bExists := order[ids[j]]
		if aExists && bExists {
			return a < b
		}
		if aExists {
			return true
		}
		if bExists {
			return false
		}
		return ids[i] < ids[j]
	})
	result := make([]models.Playlist, 0, len(ids))
	for _, id := range ids {
		if pl, ok := s.Playlists[id]; ok {
			result = append(result, pl)
		}
	}
	return result
}
