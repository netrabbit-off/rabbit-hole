package main

import (
	"encoding/json"
	"errors"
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

func NewServer() (*Server, error) {
	recommender, err := newRecommender()
	if err != nil {
		return nil, err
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

	s.loadArtworks()
	s.buildPlaylists()

	return s, nil
}

// Безопасно получает абсолютный путь к музыкальному файлу.
func audioPath(filename string) (string, error) {
	root, err := filepath.Abs(MusicDir)
	if err != nil {
		return "", err
	}

	path := filepath.Join(root, filepath.Clean(filename))

	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(root, absolutePath)
	if err != nil ||
		rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid file path")
	}

	return absolutePath, nil
}

// Загружает встроенные обложки.
func (s *Server) loadArtworks() {
	for id, track := range s.tracks {
		path, err := audioPath(track.File)
		if err != nil {
			log.Printf("artwork: invalid path for %s: %v", id, err)
			continue
		}

		file, err := os.Open(path)
		if err != nil {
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
	}

	log.Printf("artwork: loaded %d covers", len(s.artworks))
}

// Создаёт список плейлистов из найденных кластеров.
func (s *Server) buildPlaylists() {
	s.playlists = make(map[string]Playlist)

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
}

// Генерирует новую сессию подборок.
// Вызывается при открытии списка плейлистов.
func (s *Server) startSessionLocked() {
	s.state.Sessions = make(map[string][]string)
	s.state.Offsets = make(map[string]int)

	feedback := s.state.Feedback
	playback := s.state.Playback

	// Replay Mix.
	s.state.Sessions["replay-mix"] = s.recommender.replayMix(
		feedback,
		playback,
	)

	// Discover Mix.
	s.state.Sessions["discover-mix"] = s.recommender.discoverMix(
		feedback,
		playback,
	)

	// Акустические миксы.
	for clusterID, ids := range s.recommender.Clusters {
		playlistID := recommendationPlaylistID(clusterID)

		ranked := s.recommender.rankedCluster(
			ids,
			feedback,
			playback,
		)

		s.state.Sessions[playlistID] = ranked
	}

	// Первые 50 считаются уже выданными.
	for playlistID, ids := range s.state.Sessions {
		if len(ids) < BatchSize {
			s.state.Offsets[playlistID] = len(ids)
		} else {
			s.state.Offsets[playlistID] = BatchSize
		}
	}

	if err := saveRecommendationState(s.state); err != nil {
		log.Printf("recommendations: cannot save session: %v", err)
	}
}

// Преобразует ID треков в объекты Track.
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

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)

	r.Get("/v1/playlists", s.getPlaylists)
	r.Get("/v1/playlists/{id}", s.getPlaylistTracksHandler)

	r.Post("/v1/playlists/{id}/next", s.nextPlaylistBatch)
	r.Post("/v1/recommendations/{id}/next", s.nextPlaylistBatch)

	r.Put("/v1/me/tracks/{id}/feedback", s.setFeedback)
	r.Post("/v1/me/tracks/{id}/playback-events", s.playbackEvent)

	r.Get("/v1/stream/{id}", s.streamTrack)
	r.Get("/v1/artwork/{id}", s.getArtwork)

	return r
}

// GET /v1/playlists
func (s *Server) getPlaylists(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()

	s.startSessionLocked()

	result := make([]Playlist, 0, len(s.playlists))
	for _, playlist := range s.playlists {
		result = append(result, playlist)
	}

	s.mu.Unlock()

	sort.Slice(result, func(i, j int) bool {
		order := map[string]int{
			"replay-mix":   0,
			"discover-mix": 1,
		}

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

	writeJSON(w, http.StatusOK, result)
}

// GET /v1/playlists/{id}
// Возвращает первую порцию из 50 треков.
func (s *Server) getPlaylistTracksHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	s.mu.RLock()

	if _, exists := s.playlists[id]; !exists {
		s.mu.RUnlock()
		http.Error(w, "playlist not found", http.StatusNotFound)
		return
	}

	session, exists := s.state.Sessions[id]
	if !exists {
		s.mu.RUnlock()
		http.Error(w, "playlist session not initialized", http.StatusConflict)
		return
	}

	end := BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[:end]...)
	result := s.tracksByIDs(ids)

	s.mu.RUnlock()

	writeJSON(w, http.StatusOK, result)
}

// POST /v1/playlists/{id}/next
// Возвращает следующую порцию из 50 треков.
func (s *Server) nextPlaylistBatch(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	s.mu.Lock()

	if _, exists := s.playlists[id]; !exists {
		s.mu.Unlock()
		http.Error(w, "playlist not found", http.StatusNotFound)
		return
	}

	session, exists := s.state.Sessions[id]
	if !exists {
		s.mu.Unlock()
		http.Error(w, "playlist session not initialized", http.StatusConflict)
		return
	}

	offset := s.state.Offsets[id]

	if offset >= len(session) {
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, []Track{})
		return
	}

	end := offset + BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[offset:end]...)
	s.state.Offsets[id] = end

	if err := saveRecommendationState(s.state); err != nil {
		log.Printf("recommendations: cannot save offset: %v", err)
	}

	result := s.tracksByIDs(ids)

	s.mu.Unlock()

	writeJSON(w, http.StatusOK, result)
}

// GET /v1/artwork/{id}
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
	_, _ = w.Write(artwork.Data)
}

// PUT /v1/me/tracks/{id}/feedback
func (s *Server) setFeedback(w http.ResponseWriter, r *http.Request) {
	trackID := chi.URLParam(r, "id")

	var req FeedbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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

	if req.Value == "none" {
		delete(s.state.Feedback, trackID)
	} else {
		s.state.Feedback[trackID] = req.Value
	}

	if err := saveRecommendationState(s.state); err != nil {
		log.Printf("recommendations: feedback save error: %v", err)
		http.Error(w, "cannot save feedback", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// POST /v1/me/tracks/{id}/playback-events
func (s *Server) playbackEvent(w http.ResponseWriter, r *http.Request) {
	trackID := chi.URLParam(r, "id")

	var req PlaybackEventRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	allowedEvents := map[string]bool{
		"play":  true,
		"pause": true,
		"skip":  true,
		"ended": true,
	}

	if !allowedEvents[req.Event] {
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}

	if req.PositionMs < 0 {
		http.Error(w, "positionMs cannot be negative", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	s.state.Playback[trackID] = append(
		s.state.Playback[trackID],
		PlaybackRecord{
			Event: req.Event,
			At:    time.Now(),
		},
	)

	if err := saveRecommendationState(s.state); err != nil {
		log.Printf("recommendations: playback save error: %v", err)
		http.Error(w, "cannot save playback event", http.StatusInternalServerError)
		return
	}

	log.Printf(
		"playback: user=%s track=%s event=%s position=%dms",
		UserID,
		trackID,
		req.Event,
		req.PositionMs,
	)

	w.WriteHeader(http.StatusNoContent)
}

// GET /v1/stream/{id}
func (s *Server) streamTrack(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}

	file, err := os.Open(absolutePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "audio file not found", http.StatusNotFound)
		} else {
			http.Error(w, "cannot open audio file", http.StatusInternalServerError)
		}
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "invalid audio file", http.StatusInternalServerError)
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
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func main() {
	if err := os.MkdirAll(MusicDir, 0o755); err != nil {
		log.Fatal(err)
	}

	server, err := NewServer()
	if err != nil {
		log.Fatalf("cannot initialize Musya: %v", err)
	}

	log.Printf("Musya library: %d tracks", len(server.tracks))
	log.Printf("Musya clusters: %d", len(server.recommender.Clusters))

	for id, track := range server.tracks {
		path, err := audioPath(track.File)
		if err != nil {
			log.Printf("warning: invalid path for %s: %v", id, err)
			continue
		}

		if _, err := os.Stat(path); err != nil {
			log.Printf("warning: track %s file missing: %s", id, path)
		}
	}

	log.Printf("Musya API listening on %s", Port)

	httpServer := &http.Server{
		Addr:              Port,
		Handler:           server.routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	if err := httpServer.ListenAndServe(); err != nil &&
		err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
