package controllers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dhowden/tag"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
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
	maxJSONBodySize int64
	UserID          string
}

// ------------------------------------------------------------
// SERVER INITIALIZATION
// ------------------------------------------------------------

func NewService(serverURL string, maxJSONBodySize int64, userID string) (*Service, error) {
	start := time.Now()

	log.Printf("server: initializing Musya")

	recommender, err := newRecommender()
	if err != nil {
		return nil, fmt.Errorf("initialize recommender: %w", err)
	}

	s := &Service{
		Playlists:   make(map[string]models.Playlist),
		Tracks:      make(map[string]models.Track),
		Artworks:    make(map[string]models.Artwork),
		Recommender: recommender,
		State:       loadRecommendationState(),

		ServerURL:       serverURL,
		maxJSONBodySize: maxJSONBodySize,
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
func (s *Service) startSessionLocked() {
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
		if err := saveRecommendationState(s.State); err != nil {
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

	if err := saveRecommendationState(s.State); err != nil {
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

func (s *Service) tracksByIDs(ids []string) []models.Track {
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

// ------------------------------------------------------------
// GET /v1/tracks/search?q=...
// ------------------------------------------------------------

func (c *Controller) searchTracks(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	if query == "" {
		writeJSON(w, http.StatusOK, []models.Track{})
		return
	}

	lowerQuery := strings.ToLower(query)

	normalize := func(s string) string {
		var b strings.Builder
		b.Grow(len(s))
		for _, r := range strings.ToLower(s) {
			if (r >= 'a' && r <= 'z') ||
				(r >= '0' && r <= '9') ||
				r == ' ' ||
				(r >= 0x0400 && r <= 0x04FF) {
				b.WriteRune(r)
			} else {
				b.WriteRune(' ')
			}
		}
		return strings.Join(strings.Fields(b.String()), " ")
	}

	normQuery := normalize(query)
	normTokens := strings.Fields(normQuery)

	if len(normTokens) == 0 {
		writeJSON(w, http.StatusOK, []models.Track{})
		return
	}

	levenshtein := func(a, b string) int {
		ar := []rune(a)
		br := []rune(b)
		if len(ar) == 0 {
			return len(br)
		}
		if len(br) == 0 {
			return len(ar)
		}
		prev := make([]int, len(br)+1)
		cur := make([]int, len(br)+1)
		for j := 0; j <= len(br); j++ {
			prev[j] = j
		}
		for i := 1; i <= len(ar); i++ {
			cur[0] = i
			for j := 1; j <= len(br); j++ {
				cost := 1
				if ar[i-1] == br[j-1] {
					cost = 0
				}
				cur[j] = min(
					min(cur[j-1]+1, prev[j]+1),
					prev[j-1]+cost,
				)
			}
			prev, cur = cur, prev
		}
		return prev[len(br)]
	}

	maxDist := func(word string) int {
		n := len([]rune(word))
		switch {
		case n <= 3:
			return 0
		case n <= 6:
			return 1
		default:
			return 2
		}
	}

	scoreField := func(field, normField string) (int, int) {
		if field == "" {
			return 0, 0
		}

		if field == lowerQuery || normField == normQuery {
			return 300, len(normTokens)
		}

		score := 0
		if strings.HasPrefix(field, lowerQuery) || strings.HasPrefix(normField, normQuery) {
			score = max(score, 200)
		}
		if strings.Contains(field, lowerQuery) || strings.Contains(normField, normQuery) {
			score = max(score, 120)
		}

		fieldTokens := strings.Fields(normField)
		if len(fieldTokens) == 0 {
			return score, 0
		}

		matched := 0
		tokenScore := 0
		for _, qt := range normTokens {
			best := 0
			for _, ft := range fieldTokens {
				if ft == qt {
					best = max(best, 100)
					continue
				}
				if strings.HasPrefix(ft, qt) || strings.HasPrefix(qt, ft) {
					best = max(best, 70)
					continue
				}
				if strings.Contains(ft, qt) || strings.Contains(qt, ft) {
					best = max(best, 50)
					continue
				}
				d := levenshtein(qt, ft)
				if d <= maxDist(qt) {
					best = max(best, 40-d*8)
				}
			}
			if best > 0 {
				matched++
				tokenScore += best
			}
		}

		return score + tokenScore, matched
	}

	c.Service.MU.RLock()

	type scored struct {
		track    models.Track
		score    int
		matched  int
		coverage float64
	}

	results := make([]scored, 0)

	totalTokens := len(normTokens)

	for id, track := range c.Service.Tracks {
		titleRaw := strings.ToLower(track.Title)
		artistRaw := strings.ToLower(track.Artist)
		albumRaw := strings.ToLower(track.Album)

		titleNorm := normalize(track.Title)
		artistNorm := normalize(track.Artist)
		albumNorm := normalize(track.Album)

		titleScore, titleMatched := scoreField(titleRaw, titleNorm)
		artistScore, artistMatched := scoreField(artistRaw, artistNorm)
		albumScore, albumMatched := scoreField(albumRaw, albumNorm)

		matchedSet := make(map[string]bool)
		for _, qt := range normTokens {
			for _, fieldNorm := range []string{titleNorm, artistNorm, albumNorm} {
				for _, ft := range strings.Fields(fieldNorm) {
					if ft == qt ||
						strings.HasPrefix(ft, qt) ||
						strings.HasPrefix(qt, ft) ||
						strings.Contains(ft, qt) ||
						levenshtein(qt, ft) <= maxDist(qt) {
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
		score += 1000

		if score == 0 {
			continue
		}

		t := track
		t.StreamURL = c.Service.ServerURL + "/v1/stream/" + url.PathEscape(id)
		if _, exists := c.Service.Artworks[id]; exists {
			t.ArtworkURL = c.Service.ServerURL + "/v1/artwork/" + url.PathEscape(id)
		}

		results = append(results, scored{
			track:    t,
			score:    score,
			matched:  titleMatched + artistMatched + albumMatched,
			coverage: coverage,
		})
	}

	c.Service.MU.RUnlock()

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

	log.Printf(
		"search: query=%q results=%d duration=%s",
		query,
		len(out),
		time.Since(start),
	)

	writeJSON(w, http.StatusOK, out)
}

// ------------------------------------------------------------
// GET /v1/playlists
// ------------------------------------------------------------

type Controller struct {
	Service *Service
}

func NewController(service *Service) *Controller {
	return &Controller{Service: service}
}

// ------------------------------------------------------------
// ROUTES
// ------------------------------------------------------------

func (c *Controller) Routes() http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(apiRequestLogger)
	r.Use(middleware.Recoverer)

	r.Get("/v1/playlists", c.getPlaylists)
	r.Get("/v1/playlists/{id}", c.getPlaylistTracksHandler)

	r.Post("/v1/playlists/{id}/next", c.nextPlaylistBatch)
	r.Post("/v1/recommendations/{id}/next", c.nextPlaylistBatch)

	r.Put("/v1/me/tracks/{id}/feedback", c.setFeedback)
	r.Post("/v1/me/tracks/{id}/playback-events", c.playbackEvent)

	r.Get("/v1/tracks/{id}/similar", c.getSimilarTracks)
	r.Get("/v1/tracks/search", c.searchTracks)

	r.Get("/v1/stream/{id}", c.streamTrack)
	r.Get("/v1/artwork/{id}", c.getArtwork)

	return r
}

// ------------------------------------------------------------
// HTTP LOGGING
// ------------------------------------------------------------

type apiStatusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (w *apiStatusRecorder) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}

	w.status = status
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *apiStatusRecorder) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}

	n, err := w.ResponseWriter.Write(data)
	w.bytes += n

	return n, err
}

func (w *apiStatusRecorder) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}

	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *apiStatusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func apiRequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		recorder := &apiStatusRecorder{
			ResponseWriter: w,
			status:         http.StatusOK,
		}

		next.ServeHTTP(recorder, r)

		duration := time.Since(start)
		requestID := middleware.GetReqID(r.Context())

		fields := fmt.Sprintf(
			"request_id=%s method=%s path=%s remote=%s status=%d bytes=%d duration=%s",
			requestID,
			r.Method,
			r.URL.Path,
			r.RemoteAddr,
			recorder.status,
			recorder.bytes,
			duration,
		)

		switch {
		case recorder.status >= 500:
			log.Printf("http: ERROR %s", fields)
		case recorder.status >= 400:
			log.Printf("http: WARN %s", fields)
		default:
			log.Printf("http: INFO %s", fields)
		}
	})
}

// ------------------------------------------------------------
// HTTP HELPERS
// ------------------------------------------------------------

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any, maxJSONBodySize int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodySize)

	decoder := json.NewDecoder(r.Body)

	if err := decoder.Decode(destination); err != nil {
		return err
	}

	var extra any

	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}

	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("http: JSON encode error: %v", err)
	}
}

func playlistNotFound(w http.ResponseWriter) {
	http.Error(w, "playlist not found", http.StatusNotFound)
}

func (c *Controller) getPlaylists(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	c.Service.MU.Lock()

	c.Service.startSessionLocked()

	result := make([]models.Playlist, 0, len(c.Service.Playlists))

	for _, playlist := range c.Service.Playlists {
		result = append(result, playlist)
	}

	c.Service.MU.Unlock()

	order := map[string]int{
		"liked":        0,
		"replay-mix":   1,
		"discover-mix": 2,
	}

	sort.Slice(result, func(i, j int) bool {
		a, aExists := order[result[i].ID]
		b, bExists := order[result[j].ID]

		if aExists && bExists {
			return a < b
		}

		if aExists {
			return true
		}

		if bExists {
			return false
		}

		return result[i].ID < result[j].ID
	})

	log.Printf(
		"playlists: returned list: count=%d duration=%s",
		len(result),
		time.Since(start),
	)

	writeJSON(w, http.StatusOK, result)
}

// ------------------------------------------------------------
// GET /v1/playlists/{id}
// ------------------------------------------------------------

func (c *Controller) getPlaylistTracksHandler(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := chi.URLParam(r, "id")

	c.Service.MU.RLock()

	if _, exists := c.Service.Playlists[id]; !exists {
		c.Service.MU.RUnlock()
		playlistNotFound(w)
		return
	}

	session, exists := c.Service.State.Sessions[id]
	if !exists {
		c.Service.MU.RUnlock()
		http.Error(
			w,
			"playlist session not initialized",
			http.StatusConflict,
		)
		return
	}

	end := BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[:end]...)
	result := c.Service.tracksByIDs(ids)

	c.Service.MU.RUnlock()

	log.Printf(
		"playlists: returned initial batch: id=%s tracks=%d duration=%s",
		id,
		len(result),
		time.Since(start),
	)

	writeJSON(w, http.StatusOK, result)
}

// ------------------------------------------------------------
// POST /v1/playlists/{id}/next
// ------------------------------------------------------------

func (c *Controller) nextPlaylistBatch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := chi.URLParam(r, "id")

	c.Service.MU.Lock()

	if _, exists := c.Service.Playlists[id]; !exists {
		c.Service.MU.Unlock()
		playlistNotFound(w)
		return
	}

	session, exists := c.Service.State.Sessions[id]
	if !exists {
		c.Service.MU.Unlock()
		http.Error(
			w,
			"playlist session not initialized",
			http.StatusConflict,
		)
		return
	}

	offset := c.Service.State.Offsets[id]

	if offset >= len(session) {
		c.Service.MU.Unlock()

		log.Printf(
			"playlists: exhausted: id=%s total=%d",
			id,
			len(session),
		)

		writeJSON(w, http.StatusOK, []models.Track{})
		return
	}

	end := offset + BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[offset:end]...)

	previousOffset := c.Service.State.Offsets[id]
	c.Service.State.Offsets[id] = end

	if err := saveRecommendationState(c.Service.State); err != nil {
		c.Service.State.Offsets[id] = previousOffset
		c.Service.MU.Unlock()

		log.Printf(
			"playlists: failed to save offset: id=%s error=%v",
			id,
			err,
		)

		http.Error(
			w,
			"cannot save playlist progress",
			http.StatusInternalServerError,
		)
		return
	}

	result := c.Service.tracksByIDs(ids)

	c.Service.MU.Unlock()

	log.Printf(
		"playlists: next batch: id=%s offset=%d-%d returned=%d duration=%s",
		id,
		offset,
		end,
		len(result),
		time.Since(start),
	)

	writeJSON(w, http.StatusOK, result)
}

// ------------------------------------------------------------
// GET /v1/tracks/{id}/similar
// ------------------------------------------------------------

func (c *Controller) getSimilarTracks(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	c.Service.MU.RLock()

	if _, exists := c.Service.Tracks[trackID]; !exists {
		c.Service.MU.RUnlock()
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	feedbackCopy := make(map[string]string, len(c.Service.State.Feedback))
	for k, v := range c.Service.State.Feedback {
		feedbackCopy[k] = v
	}

	playbackCopy := make(map[string][]PlaybackRecord, len(c.Service.State.Playback))
	for k, v := range c.Service.State.Playback {
		playbackCopy[k] = v
	}

	c.Service.MU.RUnlock()

	ids := c.Service.Recommender.similarTracks(
		trackID,
		feedbackCopy,
		playbackCopy,
	)

	c.Service.MU.RLock()
	result := c.Service.tracksByIDs(ids)
	c.Service.MU.RUnlock()

	log.Printf(
		"similar: returned: track=%s count=%d duration=%s",
		trackID,
		len(result),
		time.Since(start),
	)

	writeJSON(w, http.StatusOK, result)
}

// ------------------------------------------------------------
// GET /v1/artwork/{id}
// ------------------------------------------------------------

func (c *Controller) getArtwork(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	c.Service.MU.RLock()
	artwork, exists := c.Service.Artworks[id]
	c.Service.MU.RUnlock()

	if !exists {
		http.Error(w, "artwork not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", artwork.MIMEType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(len(artwork.Data)))

	w.WriteHeader(http.StatusOK)

	if _, err := w.Write(artwork.Data); err != nil {
		log.Printf(
			"artwork: response write failed: id=%s error=%v",
			id,
			err,
		)
	}
}

// ------------------------------------------------------------
// PUT /v1/me/tracks/{id}/feedback
// ------------------------------------------------------------

func (c *Controller) setFeedback(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	var req models.FeedbackRequest

	if err := decodeJSON(w, r, &req, c.Service.maxJSONBodySize); err != nil {
		log.Printf(
			"feedback: invalid request: track=%s error=%v",
			trackID,
			err,
		)

		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Value != "like" &&
		req.Value != "dislike" &&
		req.Value != "none" {
		http.Error(
			w,
			"value must be like, dislike or none",
			http.StatusBadRequest,
		)
		return
	}

	c.Service.MU.Lock()
	defer c.Service.MU.Unlock()

	if _, exists := c.Service.Tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	if c.Service.State.Feedback == nil {
		c.Service.State.Feedback = make(map[string]string)
	}

	oldValue, hadOldValue := c.Service.State.Feedback[trackID]

	if req.Value == "none" {
		delete(c.Service.State.Feedback, trackID)
	} else {
		c.Service.State.Feedback[trackID] = req.Value
	}

	// Пересобираем сессию liked, чтобы плейлист сразу отражал изменения.
	likedIDs := make([]string, 0)
	for id, v := range c.Service.State.Feedback {
		if v == "like" {
			if _, exists := c.Service.Tracks[id]; exists {
				likedIDs = append(likedIDs, id)
			}
		}
	}
	sort.Strings(likedIDs)

	if c.Service.State.Sessions == nil {
		c.Service.State.Sessions = make(map[string][]string)
	}
	c.Service.State.Sessions["liked"] = likedIDs

	if c.Service.State.Offsets == nil {
		c.Service.State.Offsets = make(map[string]int)
	}
	if len(likedIDs) < BatchSize {
		c.Service.State.Offsets["liked"] = len(likedIDs)
	} else {
		c.Service.State.Offsets["liked"] = BatchSize
	}

	if err := saveRecommendationState(c.Service.State); err != nil {
		if hadOldValue {
			c.Service.State.Feedback[trackID] = oldValue
		} else {
			delete(c.Service.State.Feedback, trackID)
		}

		log.Printf(
			"feedback: save failed: track=%s error=%v",
			trackID,
			err,
		)

		http.Error(
			w,
			"cannot save feedback",
			http.StatusInternalServerError,
		)
		return
	}

	log.Printf(
		"feedback: updated: user=%s track=%s value=%s liked_total=%d duration=%s",
		c.Service.UserID,
		trackID,
		req.Value,
		len(likedIDs),
		time.Since(start),
	)

	w.WriteHeader(http.StatusNoContent)
}

// ------------------------------------------------------------
// POST /v1/me/tracks/{id}/playback-events
// ------------------------------------------------------------

func (c *Controller) playbackEvent(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	var req models.PlaybackEventRequest

	if err := decodeJSON(w, r, &req, c.Service.maxJSONBodySize); err != nil {
		log.Printf(
			"playback: invalid request: track=%s error=%v",
			trackID,
			err,
		)

		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	switch req.Event {
	case "play", "pause", "skip", "ended":
	default:
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}

	if req.PositionMs < 0 {
		http.Error(
			w,
			"positionMs cannot be negative",
			http.StatusBadRequest,
		)
		return
	}

	c.Service.MU.Lock()
	defer c.Service.MU.Unlock()

	if _, exists := c.Service.Tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	if c.Service.State.Playback == nil {
		c.Service.State.Playback = make(map[string][]PlaybackRecord)
	}

	previous := append(
		[]PlaybackRecord(nil),
		c.Service.State.Playback[trackID]...,
	)

	c.Service.State.Playback[trackID] = append(
		c.Service.State.Playback[trackID],
		PlaybackRecord{
			Event: req.Event,
			At:    time.Now(),
		},
	)

	if err := saveRecommendationState(c.Service.State); err != nil {
		c.Service.State.Playback[trackID] = previous

		log.Printf(
			"playback: save failed: track=%s event=%s error=%v",
			trackID,
			req.Event,
			err,
		)

		http.Error(
			w,
			"cannot save playback event",
			http.StatusInternalServerError,
		)
		return
	}

	log.Printf(
		"playback: recorded: user=%s track=%s event=%s position=%dms total_events=%d duration=%s",
		c.Service.UserID,
		trackID,
		req.Event,
		req.PositionMs,
		len(c.Service.State.Playback[trackID]),
		time.Since(start),
	)

	w.WriteHeader(http.StatusNoContent)
}

// ------------------------------------------------------------
// GET /v1/stream/{id}
// ------------------------------------------------------------

func (c *Controller) streamTrack(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	c.Service.MU.RLock()
	track, exists := c.Service.Tracks[trackID]
	c.Service.MU.RUnlock()

	if !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	absolutePath, err := utils.AudioPath(track.File)
	if err != nil {
		log.Printf(
			"stream: invalid path: track=%s error=%v",
			trackID,
			err,
		)

		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}

	file, err := os.Open(absolutePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "audio file not found", http.StatusNotFound)
		} else {
			http.Error(
				w,
				"cannot open audio file",
				http.StatusInternalServerError,
			)
		}

		log.Printf(
			"stream: open failed: track=%s path=%s error=%v",
			trackID,
			absolutePath,
			err,
		)

		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(
			w,
			"invalid audio file",
			http.StatusInternalServerError,
		)
		return
	}

	ext := strings.ToLower(filepath.Ext(absolutePath))

	contentTypes := map[string]string{
		".mp3":  "audio/mpeg",
		".m4a":  "audio/mp4",
		".aac":  "audio/aac",
		".ogg":  "audio/ogg",
		".opus": "audio/ogg",
		".wav":  "audio/wav",
		".flac": "audio/flac",
	}

	contentType := contentTypes[ext]
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "public, max-age=3600")

	http.ServeContent(
		w,
		r,
		filepath.Base(absolutePath),
		info.ModTime(),
		file,
	)

	log.Printf(
		"stream: served: track=%s size=%d duration=%s",
		trackID,
		info.Size(),
		time.Since(start),
	)
}
