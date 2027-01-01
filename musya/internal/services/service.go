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
	"github.com/netrabbit-off/rabbit-hole/internal/repositories"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

type Service struct {
	MU sync.RWMutex

	Repo repositories.StateRepository

	Playlists map[string]models.Playlist
	Tracks    map[string]models.Track
	Artworks  map[string]models.Artwork

	Recommender *Recommender
	State       models.RecommendationState

	Sessions map[string]models.SessionState
	Offsets  map[string]models.OffsetState

	ServerURL       string
	MaxJSONBodySize int64
	UserID          string
	BatchSize       int
}

// ------------------------------------------------------------
// SERVER INITIALIZATION
// ------------------------------------------------------------

func NewService(
	repo repositories.StateRepository,
	serverURL string, maxJSONBodySize int64,
	batchSize int, userID string,
) (*Service, error) {

	start := time.Now()

	log.Printf("server: initializing Musya")

	recommender, err := NewRecommender()
	if err != nil {
		return nil, fmt.Errorf("initialize recommender: %w", err)
	}

	s := &Service{
		Playlists: make(map[string]models.Playlist),
		Tracks:    make(map[string]models.Track),
		Artworks:  make(map[string]models.Artwork),

		Repo: repo,

		Recommender: recommender,
		Sessions:    map[string]models.SessionState{},
		Offsets:     map[string]models.OffsetState{},
		State: models.RecommendationState{
			Feedback: make(map[string]models.FeedbackState),
			Playback: make(map[string]models.PlaybackState),
		},

		ServerURL:       serverURL,
		MaxJSONBodySize: maxJSONBodySize,
		BatchSize:       batchSize,
		UserID:          userID,
	}

	if err := s.loadPersistedState(); err != nil {
		log.Printf("error: load persissted state: %v", err)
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

// State
func (s *Service) loadPersistedState() error {
	fb, err := s.Repo.LoadAllFeedback()
	if err != nil {
		return fmt.Errorf("load feedback: %w", err)
	}

	pb, err := s.Repo.LoadAllPlayback()
	if err != nil {
		return fmt.Errorf("load playback: %w", err)
	}

	for userID, items := range fb {
		s.State.Feedback[userID] = models.FeedbackState{Items: items}
	}
	for userID, items := range pb {
		s.State.Playback[userID] = models.PlaybackState{Items: items}
	}

	log.Printf(
		"server: state loaded: users_feedback=%d users_playback=%d",
		len(fb), len(pb),
	)

	return nil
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
			Subtitle: "Персональная подборка",
		}
	}

	log.Printf(
		"playlists: built: total=%d acoustic=%d",
		len(s.Playlists),
		len(clusterIDs),
	)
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
