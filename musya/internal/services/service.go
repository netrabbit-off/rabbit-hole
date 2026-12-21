package services

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dhowden/tag"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

type Service struct {
	MU sync.RWMutex

	Playlists map[string]models.Playlist
	Tracks    map[string]models.Track
	Artworks  map[string]models.Artwork

	Recommender *Recommender
	State       RecommendationState

	ServerURL       string
	MaxJSONBodySize int64
	UserID          string
	BatchSize       int
}

// ------------------------------------------------------------
// SERVER INITIALIZATION
// ------------------------------------------------------------

func NewService(serverURL string, maxJSONBodySize int64, batchSize int, userID string) (*Service, error) {
	start := time.Now()

	log.Printf("server: initializing Musya")

	recommender, err := NewRecommender()
	if err != nil {
		return nil, fmt.Errorf("initialize recommender: %w", err)
	}

	s := &Service{
		Playlists:   make(map[string]models.Playlist),
		Tracks:      make(map[string]models.Track),
		Artworks:    make(map[string]models.Artwork),
		Recommender: recommender,
		State:       LoadRecommendationState(),

		ServerURL:       serverURL,
		MaxJSONBodySize: maxJSONBodySize,
		BatchSize:       batchSize,
		UserID:          serverURL,
	}

	for id, audioTrack := range recommender.Tracks {
		s.Tracks[id] = audioTrack.Track
	}

	log.Printf(
		"server: tracks registered: %d",
		len(s.Tracks),
	)

	s.loadArtworks()
	s.buildPlaylists()

	log.Printf(
		"server: initialized: tracks=%d playlists=%d artworks=%d duration=%s",
		len(s.Tracks),
		len(s.Playlists),
		len(s.Artworks),
		time.Since(start),
	)

	return s, nil
}

// ------------------------------------------------------------
// ARTWORKS
// ------------------------------------------------------------

func (s *Service) loadArtworks() {
	start := time.Now()

	var (
		loaded  int
		missing int
		invalid int
	)

	for id, track := range s.Tracks {
		path, err := utils.AudioPath(track.File)
		if err != nil {
			invalid++
			log.Printf(
				"artwork: invalid path: track=%s error=%v",
				id,
				err,
			)
			continue
		}

		file, err := os.Open(path)
		if err != nil {
			missing++
			continue
		}

		metadata, err := tag.ReadFrom(file)
		_ = file.Close()

		if err != nil {
			continue
		}

		picture := metadata.Picture()
		if picture == nil || len(picture.Data) == 0 {
			continue
		}

		mimeType := picture.MIMEType
		if mimeType == "" {
			mimeType = http.DetectContentType(picture.Data)
		}

		s.Artworks[id] = models.Artwork{
			Data:     picture.Data,
			MIMEType: mimeType,
		}

		loaded++
	}

	log.Printf(
		"artwork: scan completed: loaded=%d missing=%d invalid_paths=%d duration=%s",
		loaded,
		missing,
		invalid,
		time.Since(start),
	)
}

// ------------------------------------------------------------
// SEARCH
// ------------------------------------------------------------
func (s *Service) Search(query string) ([]models.Track, error) {
	normQuery := utils.Normalize(query)
	lowerQuery := strings.ToLower(query)
	normTokens := strings.Fields(normQuery)
	if len(normTokens) == 0 {
		return nil, errors.New("no results found")
	}

	s.MU.RLock()

	type scored struct {
		track    models.Track
		score    int
		matched  int
		coverage float64
	}

	results := make([]scored, 0)

	totalTokens := len(normTokens)

	for id, track := range s.Tracks {
		titleRaw := strings.ToLower(track.Title)
		artistRaw := strings.ToLower(track.Artist)
		albumRaw := strings.ToLower(track.Album)

		titleNorm := utils.Normalize(track.Title)
		artistNorm := utils.Normalize(track.Artist)
		albumNorm := utils.Normalize(track.Album)

		titleScore, titleMatched := utils.ScoreField(titleRaw, titleNorm, normQuery, lowerQuery, normTokens)
		artistScore, artistMatched := utils.ScoreField(artistRaw, artistNorm, normQuery, lowerQuery, normTokens)
		albumScore, albumMatched := utils.ScoreField(albumRaw, albumNorm, normQuery, lowerQuery, normTokens)

		matchedSet := make(map[string]bool)
		for _, qt := range normTokens {
			for _, fieldNorm := range []string{titleNorm, artistNorm, albumNorm} {
				for _, ft := range strings.Fields(fieldNorm) {
					if ft == qt ||
						strings.HasPrefix(ft, qt) ||
						strings.HasPrefix(qt, ft) ||
						strings.Contains(ft, qt) ||
						utils.Levenshtein(qt, ft) <= utils.MaxDist(qt) {
						matchedSet[qt] = true
						break
					}
				}
				if matchedSet[qt] {
					break
				}
			}
		}

		// persent of matched %
		coverage := float64(len(matchedSet)) / float64(totalTokens)
		if coverage < 1.0 {
			continue
		}

		score := titleScore*3 + artistScore*2 + albumScore
		if score == 0 {
			continue
		}

		t := track
		t.StreamURL = s.ServerURL + "/v1/stream/" + url.PathEscape(id)
		if _, exists := s.Artworks[id]; exists {
			t.ArtworkURL = s.ServerURL + "/v1/artwork/" + url.PathEscape(id)
		}

		results = append(results, scored{
			track:    t,
			score:    score,
			matched:  titleMatched + artistMatched + albumMatched,
			coverage: coverage,
		})
	}

	s.MU.RUnlock()

	sort.Slice(results, func(i, j int) bool {
		if results[i].score == results[j].score {
			if results[i].matched == results[j].matched {
				if results[i].track.Title == results[j].track.Title {
					return results[i].track.ID < results[j].track.ID
				}
				return results[i].track.Title < results[j].track.Title
			}
			return results[i].matched > results[j].matched
		}
		return results[i].score > results[j].score
	})

	const limit = 50
	if len(results) > limit {
		results = results[:limit]
	}

	out := make([]models.Track, 0, len(results))
	for _, r := range results {
		out = append(out, r.track)
	}

	return out, nil
}

// ------------------------------------------------------------
// PLAYLISTS
// ------------------------------------------------------------

func (s *Service) buildPlaylists() {
	s.Playlists = make(map[string]models.Playlist)

	s.Playlists["liked"] = models.Playlist{
		ID:       "liked",
		Title:    "Понравившаяся музыка",
		Subtitle: "Треки, которые тебе понравились",
	}

	s.Playlists["replay-mix"] = models.Playlist{
		ID:       "replay-mix",
		Title:    "Replay Mix",
		Subtitle: "Твоя история прослушивания",
	}

	s.Playlists["discover-mix"] = models.Playlist{
		ID:       "discover-mix",
		Title:    "Discover Mix",
		Subtitle: "Музыка рядом с твоими предпочтениями",
	}

	clusterIDs := make([]int, 0, len(s.Recommender.Clusters))

	for clusterID := range s.Recommender.Clusters {
		clusterIDs = append(clusterIDs, clusterID)
	}

	sort.Ints(clusterIDs)

	for _, clusterID := range clusterIDs {
		id := recommendationPlaylistID(clusterID)

		s.Playlists[id] = models.Playlist{
			ID:       id,
			Title:    "Микс " + strconv.Itoa(clusterID+1),
			Subtitle: "Персональная акустическая подборка",
		}
	}

	log.Printf(
		"playlists: built: total=%d acoustic=%d",
		len(s.Playlists),
		len(clusterIDs),
	)
}

// startSessionLocked создаёт сессии только если их ещё нет.
// Повторный GET /v1/playlists не сбрасывает пагинацию.
// startSessionLocked создаёт недостающие сессии, не сбрасывая уже существующие.
func (s *Service) StartSessionLocked() {
	start := time.Now()

	if s.State.Sessions == nil {
		s.State.Sessions = make(map[string][]string)
	}
	if s.State.Offsets == nil {
		s.State.Offsets = make(map[string]int)
	}

	// Если совсем нет сессий — создаём всё с нуля (как раньше).
	if len(s.State.Sessions) == 0 {
		s.resetSessionsLocked()
		return
	}

	// Дозаполняем недостающие сессии (например, liked после обновления).
	added := 0

	if _, exists := s.State.Sessions["liked"]; !exists {
		likedIDs := make([]string, 0)
		for id, value := range s.State.Feedback {
			if value == "like" {
				if _, exists := s.Recommender.Tracks[id]; exists {
					likedIDs = append(likedIDs, id)
				}
			}
		}
		sort.Strings(likedIDs)
		s.State.Sessions["liked"] = likedIDs
		if len(likedIDs) < BatchSize {
			s.State.Offsets["liked"] = len(likedIDs)
		} else {
			s.State.Offsets["liked"] = BatchSize
		}
		added++
	}

	if _, exists := s.State.Sessions["replay-mix"]; !exists {
		s.State.Sessions["replay-mix"] = s.Recommender.replayMix(
			s.State.Feedback, s.State.Playback,
		)
		added++
	}

	if _, exists := s.State.Sessions["discover-mix"]; !exists {
		s.State.Sessions["discover-mix"] = s.Recommender.discoverMix(
			s.State.Feedback, s.State.Playback,
		)
		added++
	}

	for clusterID, ids := range s.Recommender.Clusters {
		playlistID := recommendationPlaylistID(clusterID)
		if _, exists := s.State.Sessions[playlistID]; exists {
			continue
		}
		ranked := s.Recommender.rankedCluster(ids, s.State.Feedback, s.State.Playback)
		s.State.Sessions[playlistID] = ranked
		if len(ranked) < BatchSize {
			s.State.Offsets[playlistID] = len(ranked)
		} else {
			s.State.Offsets[playlistID] = BatchSize
		}
		added++
	}

	if added > 0 {
		if err := SaveRecommendationState(s.State); err != nil {
			log.Printf("playlists: failed to save session: %v", err)
		}
		log.Printf(
			"playlists: sessions added: added=%d total=%d duration=%s",
			added, len(s.State.Sessions), time.Since(start),
		)
	} else {
		log.Printf(
			"playlists: session already initialized: playlists=%d duration=%s",
			len(s.State.Sessions), time.Since(start),
		)
	}
}

// resetSessionsLocked полностью пересоздаёт сессии и сбрасывает offsets.
func (s *Service) resetSessionsLocked() {
	start := time.Now()

	s.State.Sessions = make(map[string][]string)
	s.State.Offsets = make(map[string]int)

	feedback := s.State.Feedback
	playback := s.State.Playback

	s.State.Sessions["replay-mix"] = s.Recommender.replayMix(
		feedback,
		playback,
	)

	s.State.Sessions["discover-mix"] = s.Recommender.discoverMix(
		feedback,
		playback,
	)

	likedIDs := make([]string, 0)
	for id, value := range feedback {
		if value == "like" {
			if _, exists := s.Recommender.Tracks[id]; exists {
				likedIDs = append(likedIDs, id)
			}
		}
	}
	sort.Strings(likedIDs)
	s.State.Sessions["liked"] = likedIDs

	for clusterID, ids := range s.Recommender.Clusters {
		playlistID := recommendationPlaylistID(clusterID)

		ranked := s.Recommender.rankedCluster(
			ids,
			feedback,
			playback,
		)

		s.State.Sessions[playlistID] = ranked
	}

	for playlistID, ids := range s.State.Sessions {
		if len(ids) < BatchSize {
			s.State.Offsets[playlistID] = len(ids)
		} else {
			s.State.Offsets[playlistID] = BatchSize
		}
	}

	if err := SaveRecommendationState(s.State); err != nil {
		log.Printf(
			"playlists: failed to save session: %v",
			err,
		)
	}

	log.Printf(
		"playlists: session generated: playlists=%d feedback=%d playback_tracks=%d duration=%s",
		len(s.State.Sessions),
		len(feedback),
		len(playback),
		time.Since(start),
	)

	for id, tracks := range s.State.Sessions {
		log.Printf(
			"playlists: session: id=%s tracks=%d initial_offset=%d",
			id,
			len(tracks),
			s.State.Offsets[id],
		)
	}
}

func (s *Service) TracksByIDs(ids []string) []models.Track {
	result := make([]models.Track, 0, len(ids))

	for _, id := range ids {
		track, exists := s.Tracks[id]
		if !exists {
			continue
		}

		track.StreamURL = s.ServerURL + "/v1/stream/" + url.PathEscape(id)

		if _, exists := s.Artworks[id]; exists {
			track.ArtworkURL = s.ServerURL + "/v1/artwork/" + url.PathEscape(id)
		}

		result = append(result, track)
	}

	return result
}
