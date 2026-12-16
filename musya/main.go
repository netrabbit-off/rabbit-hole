package main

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
)

var MusicDir = filepath.Join(os.Getenv("HOME"), "disk", "Music")

const (
	Port      = ":8090"
	ServerURL = "http://10.242.32.63:8090"
	UserID    = "demo-user"

	maxJSONBodySize = 1 << 20 // 1 MB
)

type Playlist struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	ArtworkURL string `json:"artworkUrl,omitempty"`
}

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

type Artwork struct {
	Data     []byte
	MIMEType string
}

type FeedbackRequest struct {
	Value string `json:"value"`
}

type PlaybackEventRequest struct {
	Event      string `json:"event"`
	PositionMs int64  `json:"positionMs"`
}

type Server struct {
	mu sync.RWMutex

	playlists map[string]Playlist
	tracks    map[string]Track
	artworks  map[string]Artwork

	recommender *Recommender
	state       RecommendationState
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
// SERVER INITIALIZATION
// ------------------------------------------------------------

func NewServer() (*Server, error) {
	start := time.Now()

	log.Printf("server: initializing Musya")

	recommender, err := newRecommender()
	if err != nil {
		return nil, fmt.Errorf("initialize recommender: %w", err)
	}

	s := &Server{
		playlists:   make(map[string]Playlist),
		tracks:      make(map[string]Track),
		artworks:    make(map[string]Artwork),
		recommender: recommender,
		state:       loadRecommendationState(),
	}

	for id, audioTrack := range recommender.Tracks {
		s.tracks[id] = audioTrack.Track
	}

	log.Printf(
		"server: tracks registered: %d",
		len(s.tracks),
	)

	s.loadArtworks()
	s.buildPlaylists()

	log.Printf(
		"server: initialized: tracks=%d playlists=%d artworks=%d duration=%s",
		len(s.tracks),
		len(s.playlists),
		len(s.artworks),
		time.Since(start),
	)

	return s, nil
}

// ------------------------------------------------------------
// PATH SECURITY
// ------------------------------------------------------------

func audioPath(filename string) (string, error) {
	if filename == "" {
		return "", errors.New("empty filename")
	}

	if filepath.IsAbs(filename) {
		return "", errors.New("absolute paths are not allowed")
	}

	root, err := filepath.Abs(MusicDir)
	if err != nil {
		return "", fmt.Errorf("resolve music directory: %w", err)
	}

	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve music directory symlinks: %w", err)
	}

	cleaned := filepath.Clean(filename)

	if cleaned == "." || cleaned == ".." ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid file path")
	}

	path := filepath.Join(root, cleaned)

	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve audio path: %w", err)
	}

	rel, err := filepath.Rel(root, absolutePath)
	if err != nil {
		return "", fmt.Errorf("check audio path: %w", err)
	}

	if rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes music directory")
	}

	resolvedPath, err := filepath.EvalSymlinks(absolutePath)
	if err != nil {
		return "", fmt.Errorf("resolve audio file: %w", err)
	}

	resolvedRel, err := filepath.Rel(root, resolvedPath)
	if err != nil {
		return "", fmt.Errorf("check resolved audio path: %w", err)
	}

	if resolvedRel == ".." ||
		strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) {
		return "", errors.New("symlink escapes music directory")
	}

	return resolvedPath, nil
}

// ------------------------------------------------------------
// ARTWORKS
// ------------------------------------------------------------

func (s *Server) loadArtworks() {
	start := time.Now()

	var (
		loaded  int
		missing int
		invalid int
	)

	for id, track := range s.tracks {
		path, err := audioPath(track.File)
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

		s.artworks[id] = Artwork{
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

func (s *Server) buildPlaylists() {
	s.playlists = make(map[string]Playlist)

	s.playlists["liked"] = Playlist{
		ID:       "liked",
		Title:    "Понравившаяся музыка",
		Subtitle: "Треки, которые тебе понравились",
	}

	s.playlists["replay-mix"] = Playlist{
		ID:       "replay-mix",
		Title:    "Replay Mix",
		Subtitle: "Твоя история прослушивания",
	}

	s.playlists["discover-mix"] = Playlist{
		ID:       "discover-mix",
		Title:    "Discover Mix",
		Subtitle: "Музыка рядом с твоими предпочтениями",
	}

	clusterIDs := make([]int, 0, len(s.recommender.Clusters))

	for clusterID := range s.recommender.Clusters {
		clusterIDs = append(clusterIDs, clusterID)
	}

	sort.Ints(clusterIDs)

	for _, clusterID := range clusterIDs {
		id := recommendationPlaylistID(clusterID)

		s.playlists[id] = Playlist{
			ID:       id,
			Title:    "Микс " + strconv.Itoa(clusterID+1),
			Subtitle: "Персональная акустическая подборка",
		}
	}

	log.Printf(
		"playlists: built: total=%d acoustic=%d",
		len(s.playlists),
		len(clusterIDs),
	)
}

// startSessionLocked создаёт сессии только если их ещё нет.
// Повторный GET /v1/playlists не сбрасывает пагинацию.
// startSessionLocked создаёт недостающие сессии, не сбрасывая уже существующие.
func (s *Server) startSessionLocked() {
	start := time.Now()

	if s.state.Sessions == nil {
		s.state.Sessions = make(map[string][]string)
	}
	if s.state.Offsets == nil {
		s.state.Offsets = make(map[string]int)
	}

	// Если совсем нет сессий — создаём всё с нуля (как раньше).
	if len(s.state.Sessions) == 0 {
		s.resetSessionsLocked()
		return
	}

	// Дозаполняем недостающие сессии (например, liked после обновления).
	added := 0

	if _, exists := s.state.Sessions["liked"]; !exists {
		likedIDs := make([]string, 0)
		for id, value := range s.state.Feedback {
			if value == "like" {
				if _, exists := s.recommender.Tracks[id]; exists {
					likedIDs = append(likedIDs, id)
				}
			}
		}
		sort.Strings(likedIDs)
		s.state.Sessions["liked"] = likedIDs
		if len(likedIDs) < BatchSize {
			s.state.Offsets["liked"] = len(likedIDs)
		} else {
			s.state.Offsets["liked"] = BatchSize
		}
		added++
	}

	if _, exists := s.state.Sessions["replay-mix"]; !exists {
		s.state.Sessions["replay-mix"] = s.recommender.replayMix(
			s.state.Feedback, s.state.Playback,
		)
		added++
	}

	if _, exists := s.state.Sessions["discover-mix"]; !exists {
		s.state.Sessions["discover-mix"] = s.recommender.discoverMix(
			s.state.Feedback, s.state.Playback,
		)
		added++
	}

	for clusterID, ids := range s.recommender.Clusters {
		playlistID := recommendationPlaylistID(clusterID)
		if _, exists := s.state.Sessions[playlistID]; exists {
			continue
		}
		ranked := s.recommender.rankedCluster(ids, s.state.Feedback, s.state.Playback)
		s.state.Sessions[playlistID] = ranked
		if len(ranked) < BatchSize {
			s.state.Offsets[playlistID] = len(ranked)
		} else {
			s.state.Offsets[playlistID] = BatchSize
		}
		added++
	}

	if added > 0 {
		if err := saveRecommendationState(s.state); err != nil {
			log.Printf("playlists: failed to save session: %v", err)
		}
		log.Printf(
			"playlists: sessions added: added=%d total=%d duration=%s",
			added, len(s.state.Sessions), time.Since(start),
		)
	} else {
		log.Printf(
			"playlists: session already initialized: playlists=%d duration=%s",
			len(s.state.Sessions), time.Since(start),
		)
	}
}

// resetSessionsLocked полностью пересоздаёт сессии и сбрасывает offsets.
func (s *Server) resetSessionsLocked() {
	start := time.Now()

	s.state.Sessions = make(map[string][]string)
	s.state.Offsets = make(map[string]int)

	feedback := s.state.Feedback
	playback := s.state.Playback

	s.state.Sessions["replay-mix"] = s.recommender.replayMix(
		feedback,
		playback,
	)

	s.state.Sessions["discover-mix"] = s.recommender.discoverMix(
		feedback,
		playback,
	)

	likedIDs := make([]string, 0)
	for id, value := range feedback {
		if value == "like" {
			if _, exists := s.recommender.Tracks[id]; exists {
				likedIDs = append(likedIDs, id)
			}
		}
	}
	sort.Strings(likedIDs)
	s.state.Sessions["liked"] = likedIDs

	for clusterID, ids := range s.recommender.Clusters {
		playlistID := recommendationPlaylistID(clusterID)

		ranked := s.recommender.rankedCluster(
			ids,
			feedback,
			playback,
		)

		s.state.Sessions[playlistID] = ranked
	}

	for playlistID, ids := range s.state.Sessions {
		if len(ids) < BatchSize {
			s.state.Offsets[playlistID] = len(ids)
		} else {
			s.state.Offsets[playlistID] = BatchSize
		}
	}

	if err := saveRecommendationState(s.state); err != nil {
		log.Printf(
			"playlists: failed to save session: %v",
			err,
		)
	}

	log.Printf(
		"playlists: session generated: playlists=%d feedback=%d playback_tracks=%d duration=%s",
		len(s.state.Sessions),
		len(feedback),
		len(playback),
		time.Since(start),
	)

	for id, tracks := range s.state.Sessions {
		log.Printf(
			"playlists: session: id=%s tracks=%d initial_offset=%d",
			id,
			len(tracks),
			s.state.Offsets[id],
		)
	}
}

func (s *Server) tracksByIDs(ids []string) []Track {
	result := make([]Track, 0, len(ids))

	for _, id := range ids {
		track, exists := s.tracks[id]
		if !exists {
			continue
		}

		track.StreamURL = ServerURL + "/v1/stream/" + url.PathEscape(id)

		if _, exists := s.artworks[id]; exists {
			track.ArtworkURL = ServerURL + "/v1/artwork/" + url.PathEscape(id)
		}

		result = append(result, track)
	}

	return result
}

// ------------------------------------------------------------
// GET /v1/tracks/search?q=...
// ------------------------------------------------------------

func (s *Server) searchTracks(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	if query == "" {
		writeJSON(w, http.StatusOK, []Track{})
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
		writeJSON(w, http.StatusOK, []Track{})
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

	s.mu.RLock()

	type scored struct {
		track    Track
		score    int
		matched  int
		coverage float64
	}

	results := make([]scored, 0)

	totalTokens := len(normTokens)

	for id, track := range s.tracks {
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
		t.StreamURL = ServerURL + "/v1/stream/" + url.PathEscape(id)
		if _, exists := s.artworks[id]; exists {
			t.ArtworkURL = ServerURL + "/v1/artwork/" + url.PathEscape(id)
		}

		results = append(results, scored{
			track:    t,
			score:    score,
			matched:  titleMatched + artistMatched + albumMatched,
			coverage: coverage,
		})
	}

	s.mu.RUnlock()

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

	out := make([]Track, 0, len(results))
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
// ROUTES
// ------------------------------------------------------------

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(apiRequestLogger)
	r.Use(middleware.Recoverer)

	r.Get("/v1/playlists", s.getPlaylists)
	r.Get("/v1/playlists/{id}", s.getPlaylistTracksHandler)

	r.Post("/v1/playlists/{id}/next", s.nextPlaylistBatch)
	r.Post("/v1/recommendations/{id}/next", s.nextPlaylistBatch)

	r.Put("/v1/me/tracks/{id}/feedback", s.setFeedback)
	r.Post("/v1/me/tracks/{id}/playback-events", s.playbackEvent)

	r.Get("/v1/tracks/{id}/similar", s.getSimilarTracks)
	r.Get("/v1/tracks/search", s.searchTracks)

	r.Get("/v1/stream/{id}", s.streamTrack)
	r.Get("/v1/artwork/{id}", s.getArtwork)

	return r
}

// ------------------------------------------------------------
// HTTP HELPERS
// ------------------------------------------------------------

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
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

// ------------------------------------------------------------
// GET /v1/playlists
// ------------------------------------------------------------

func (s *Server) getPlaylists(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	s.mu.Lock()

	s.startSessionLocked()

	result := make([]Playlist, 0, len(s.playlists))

	for _, playlist := range s.playlists {
		result = append(result, playlist)
	}

	s.mu.Unlock()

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

func (s *Server) getPlaylistTracksHandler(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := chi.URLParam(r, "id")

	s.mu.RLock()

	if _, exists := s.playlists[id]; !exists {
		s.mu.RUnlock()
		playlistNotFound(w)
		return
	}

	session, exists := s.state.Sessions[id]
	if !exists {
		s.mu.RUnlock()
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
	result := s.tracksByIDs(ids)

	s.mu.RUnlock()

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

func (s *Server) nextPlaylistBatch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := chi.URLParam(r, "id")

	s.mu.Lock()

	if _, exists := s.playlists[id]; !exists {
		s.mu.Unlock()
		playlistNotFound(w)
		return
	}

	session, exists := s.state.Sessions[id]
	if !exists {
		s.mu.Unlock()
		http.Error(
			w,
			"playlist session not initialized",
			http.StatusConflict,
		)
		return
	}

	offset := s.state.Offsets[id]

	if offset >= len(session) {
		s.mu.Unlock()

		log.Printf(
			"playlists: exhausted: id=%s total=%d",
			id,
			len(session),
		)

		writeJSON(w, http.StatusOK, []Track{})
		return
	}

	end := offset + BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[offset:end]...)

	previousOffset := s.state.Offsets[id]
	s.state.Offsets[id] = end

	if err := saveRecommendationState(s.state); err != nil {
		s.state.Offsets[id] = previousOffset
		s.mu.Unlock()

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

	result := s.tracksByIDs(ids)

	s.mu.Unlock()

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

func (s *Server) getSimilarTracks(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	s.mu.RLock()

	if _, exists := s.tracks[trackID]; !exists {
		s.mu.RUnlock()
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	feedbackCopy := make(map[string]string, len(s.state.Feedback))
	for k, v := range s.state.Feedback {
		feedbackCopy[k] = v
	}

	playbackCopy := make(map[string][]PlaybackRecord, len(s.state.Playback))
	for k, v := range s.state.Playback {
		playbackCopy[k] = v
	}

	s.mu.RUnlock()

	ids := s.recommender.similarTracks(
		trackID,
		feedbackCopy,
		playbackCopy,
	)

	s.mu.RLock()
	result := s.tracksByIDs(ids)
	s.mu.RUnlock()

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

func (s *Server) getArtwork(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	s.mu.RLock()
	artwork, exists := s.artworks[id]
	s.mu.RUnlock()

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

func (s *Server) setFeedback(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	var req FeedbackRequest

	if err := decodeJSON(w, r, &req); err != nil {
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

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	if s.state.Feedback == nil {
		s.state.Feedback = make(map[string]string)
	}

	oldValue, hadOldValue := s.state.Feedback[trackID]

	if req.Value == "none" {
		delete(s.state.Feedback, trackID)
	} else {
		s.state.Feedback[trackID] = req.Value
	}

	// Пересобираем сессию liked, чтобы плейлист сразу отражал изменения.
	likedIDs := make([]string, 0)
	for id, v := range s.state.Feedback {
		if v == "like" {
			if _, exists := s.tracks[id]; exists {
				likedIDs = append(likedIDs, id)
			}
		}
	}
	sort.Strings(likedIDs)

	if s.state.Sessions == nil {
		s.state.Sessions = make(map[string][]string)
	}
	s.state.Sessions["liked"] = likedIDs

	if s.state.Offsets == nil {
		s.state.Offsets = make(map[string]int)
	}
	if len(likedIDs) < BatchSize {
		s.state.Offsets["liked"] = len(likedIDs)
	} else {
		s.state.Offsets["liked"] = BatchSize
	}

	if err := saveRecommendationState(s.state); err != nil {
		if hadOldValue {
			s.state.Feedback[trackID] = oldValue
		} else {
			delete(s.state.Feedback, trackID)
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
		UserID,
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

func (s *Server) playbackEvent(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	var req PlaybackEventRequest

	if err := decodeJSON(w, r, &req); err != nil {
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

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	if s.state.Playback == nil {
		s.state.Playback = make(map[string][]PlaybackRecord)
	}

	previous := append(
		[]PlaybackRecord(nil),
		s.state.Playback[trackID]...,
	)

	s.state.Playback[trackID] = append(
		s.state.Playback[trackID],
		PlaybackRecord{
			Event: req.Event,
			At:    time.Now(),
		},
	)

	if err := saveRecommendationState(s.state); err != nil {
		s.state.Playback[trackID] = previous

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
		UserID,
		trackID,
		req.Event,
		req.PositionMs,
		len(s.state.Playback[trackID]),
		time.Since(start),
	)

	w.WriteHeader(http.StatusNoContent)
}

// ------------------------------------------------------------
// GET /v1/stream/{id}
// ------------------------------------------------------------

func (s *Server) streamTrack(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trackID := chi.URLParam(r, "id")

	s.mu.RLock()
	track, exists := s.tracks[trackID]
	s.mu.RUnlock()

	if !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	absolutePath, err := audioPath(track.File)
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

// ------------------------------------------------------------
// MAIN
// ------------------------------------------------------------

func main() {
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)

	log.Printf("========================================")
	log.Printf("Musya starting")
	log.Printf("========================================")

	if err := os.MkdirAll(MusicDir, 0o755); err != nil {
		log.Fatalf("startup: cannot create music directory: %v", err)
	}

	absoluteMusicDir, err := filepath.Abs(MusicDir)
	if err != nil {
		log.Fatalf("startup: cannot resolve music directory: %v", err)
	}

	log.Printf("startup: music directory: %s", absoluteMusicDir)

	server, err := NewServer()
	if err != nil {
		log.Fatalf("startup: cannot initialize Musya: %v", err)
	}

	log.Printf("startup: library tracks=%d", len(server.tracks))
	log.Printf("startup: clusters=%d", len(server.recommender.Clusters))
	log.Printf("startup: playlists=%d", len(server.playlists))

	var missingFiles int

	for id, track := range server.tracks {
		path, err := audioPath(track.File)
		if err != nil {
			log.Printf(
				"startup: invalid track path: id=%s error=%v",
				id,
				err,
			)
			missingFiles++
			continue
		}

		if _, err := os.Stat(path); err != nil {
			log.Printf(
				"startup: track file unavailable: id=%s path=%s error=%v",
				id,
				path,
				err,
			)
			missingFiles++
		}
	}

	log.Printf(
		"startup: file check completed: tracks=%d unavailable=%d",
		len(server.tracks),
		missingFiles,
	)

	httpServer := &http.Server{
		Addr:              Port,
		Handler:           server.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("server: listening on %s", Port)
	log.Printf("server: public URL %s", ServerURL)

	if err := httpServer.ListenAndServe(); err != nil &&
		!errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server: failed: %v", err)
	}
}
