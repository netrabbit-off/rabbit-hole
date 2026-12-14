package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

const (
	Port      = ":8090"
	MusicDir  = "~/disk/Music"
	ServerURL = "http://localhost:8090"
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

type FeedbackRequest struct {
	Value string `json:"value"`
}

type PlaybackEventRequest struct {
	Event      string `json:"event"`
	PositionMs int64  `json:"positionMs"`
}

type Server struct {
	mu sync.RWMutex

	playlists      map[string]Playlist
	tracks         map[string]Track
	playlistTracks map[string][]string // ← это поле отсутствовало

	feedback map[string]map[string]string
	playback map[string]map[string]int
}

func NewServer() *Server {
	s := &Server{
		playlists: make(map[string]Playlist),
		tracks:    make(map[string]Track),
		feedback:  make(map[string]map[string]string),
		playback:  make(map[string]map[string]int),
	}

	s.seed()
	return s
}

func (s *Server) seed() {
	s.playlists["replay-mix"] = Playlist{
		ID:       "replay-mix",
		Title:    "Риплей Микс",
		Subtitle: "Твоя музыка",
	}

	s.playlists["mix-1"] = Playlist{
		ID:       "mix-1",
		Title:    "Микс 1",
		Subtitle: "Персональная подборка",
	}

	s.playlists["mix-2"] = Playlist{
		ID:       "mix-2",
		Title:    "Микс 2",
		Subtitle: "Ещё немного музыки",
	}

	s.playlists["mix-3"] = Playlist{
		ID:       "mix-3",
		Title:    "Микс 3",
		Subtitle: "Для прослушивания",
	}

	// Добавь сюда свои треки.
	// File — имя файла внутри MusicDir.
	s.tracks["track-1"] = Track{
		ID:         "track-1",
		Title:      "Test Track",
		Artist:     "Unknown Artist",
		Album:      "Test Album",
		DurationMs: 180000,
		File:       "track-1.mp3",
	}

	s.tracks["track-2"] = Track{
		ID:         "track-2",
		Title:      "Another Track",
		Artist:     "Unknown Artist",
		Album:      "Test Album",
		DurationMs: 210000,
		File:       "track-2.mp3",
	}

	// Список ID треков для каждого плейлиста.
	s.playlistTracks = map[string][]string{
		"replay-mix": {"track-1", "track-2"},
		"mix-1":      {"track-1"},
		"mix-2":      {"track-2"},
		"mix-3":      {"track-1", "track-2"},
	}
}

// playlistTracks хранит порядок треков в плейлистах.
func (s *Server) getPlaylistTracks(id string) []string {
	return s.playlistTracks[id]
}

func (s *Server) routes() http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)

	r.Get("/v1/playlists", s.getPlaylists)
	r.Get("/v1/playlists/{id}", s.getPlaylistTracksHandler)

	r.Put("/v1/me/tracks/{id}/feedback", s.setFeedback)
	r.Post("/v1/me/tracks/{id}/playback-events", s.playbackEvent)

	r.Get("/v1/stream/{id}", s.streamTrack)

	return r
}

func (s *Server) getPlaylists(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]Playlist, 0, len(s.playlists))
	for _, playlist := range s.playlists {
		result = append(result, playlist)
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *Server) getPlaylistTracksHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, exists := s.playlists[id]; !exists {
		http.Error(w, "playlist not found", http.StatusNotFound)
		return
	}

	ids := s.playlistTracks[id]
	result := make([]Track, 0, len(ids))

	for _, trackID := range ids {
		track, exists := s.tracks[trackID]
		if !exists {
			continue
		}

		track.StreamURL = ServerURL + "/v1/stream/" + track.ID
		result = append(result, track)
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *Server) setFeedback(w http.ResponseWriter, r *http.Request) {
	trackID := chi.URLParam(r, "id")

	var req FeedbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Value != "like" && req.Value != "dislike" && req.Value != "none" {
		http.Error(w, "value must be like, dislike or none", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	const userID = "demo-user"

	if s.feedback[userID] == nil {
		s.feedback[userID] = make(map[string]string)
	}

	if req.Value == "none" {
		delete(s.feedback[userID], trackID)
	} else {
		s.feedback[userID][trackID] = req.Value
	}

	w.WriteHeader(http.StatusNoContent)
}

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

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.tracks[trackID]; !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	const userID = "demo-user"

	if s.playback[userID] == nil {
		s.playback[userID] = make(map[string]int)
	}

	s.playback[userID][trackID]++

	log.Printf(
		"playback: user=%s track=%s event=%s position=%dms",
		userID,
		trackID,
		req.Event,
		req.PositionMs,
	)

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) streamTrack(w http.ResponseWriter, r *http.Request) {
	trackID := chi.URLParam(r, "id")

	s.mu.RLock()
	track, exists := s.tracks[trackID]
	s.mu.RUnlock()

	if !exists {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}

	// Запрещаем выход за пределы директории с музыкой.
	root, err := filepath.Abs(MusicDir)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	filePath := filepath.Join(root, filepath.Clean(track.File))
	absolutePath, err := filepath.Abs(filePath)
	if err != nil {
		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}

	rel, err := filepath.Rel(root, absolutePath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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

	// ServeContent поддерживает Range-запросы и перемотку.
	http.ServeContent(w, r, filepath.Base(absolutePath), info.ModTime(), file)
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

	server := NewServer()

	// Проверка наличия музыкальных файлов.
	for id, track := range server.tracks {
		path := filepath.Join(MusicDir, track.File)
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

	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// playlistTracks is declared here to keep the example in one file.
func init() {
	_ = strconv.IntSize
}
