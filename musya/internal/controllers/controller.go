package controllers

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/netrabbit-off/rabbit-hole/internal/middlewares"
	"github.com/netrabbit-off/rabbit-hole/internal/services"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

// ------------------------------------------------------------
// GET /v1/playlists
// ------------------------------------------------------------

type Controller struct {
	Service *services.Service
}

func NewController(service *services.Service) *Controller {
	return &Controller{Service: service}
}

// ------------------------------------------------------------
// ROUTES
// ------------------------------------------------------------

func (c *Controller) Routes() http.Handler {
	r := chi.NewRouter()

	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Content-Type"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middlewares.ApiRequestLogger)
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

	r.Get("/v1/me/feedback", c.GetFeedback)
	return r
}

// ------------------------------------------------------------
// GET /v1/tracks/search?q=...
// ------------------------------------------------------------

func (c *Controller) searchTracks(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		utils.WriteJSON(w, http.StatusOK, []models.Track{})
		return
	}

	out, err := c.Service.Search(query)
	if err != nil {
		utils.WriteJSON(w, http.StatusOK, []models.Track{})
		return
	}

	log.Printf(
		"search: query=%q results=%d duration=%s",
		query,
		len(out),
		time.Since(start),
	)

	utils.WriteJSON(w, http.StatusOK, out)
}

func (c *Controller) getPlaylists(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	c.Service.MU.Lock()

	c.Service.StartSessionLocked()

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

	utils.WriteJSON(w, http.StatusOK, result)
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
		utils.PlaylistNotFound(w)
		return
	}

	session, exists := c.Service.State.Sessions[c.Service.UserID].Items[id]
	if !exists {
		c.Service.MU.RUnlock()
		http.Error(
			w,
			"playlist session not initialized",
			http.StatusConflict,
		)
		return
	}

	end := c.Service.BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[:end]...)
	result := c.Service.TracksByIDs(ids)

	c.Service.MU.RUnlock()

	log.Printf(
		"playlists: returned initial batch: id=%s tracks=%d duration=%s",
		id,
		len(result),
		time.Since(start),
	)

	utils.WriteJSON(w, http.StatusOK, result)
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
		utils.PlaylistNotFound(w)
		return
	}

	session, exists := c.Service.State.Sessions[c.Service.UserID].Items[id]
	if !exists {
		c.Service.MU.Unlock()
		http.Error(
			w,
			"playlist session not initialized",
			http.StatusConflict,
		)
		return
	}

	offset := c.Service.State.Offsets[c.Service.UserID].Items[id]

	if offset >= len(session) {
		c.Service.MU.Unlock()

		log.Printf(
			"playlists: exhausted: id=%s total=%d",
			id,
			len(session),
		)

		utils.WriteJSON(w, http.StatusOK, []models.Track{})
		return
	}

	end := offset + c.Service.BatchSize
	if end > len(session) {
		end = len(session)
	}

	ids := append([]string(nil), session[offset:end]...)

	previousOffset := c.Service.State.Offsets[c.Service.UserID].Items[id]
	c.Service.State.Offsets[c.Service.UserID].Items[id] = end

	if err := services.SaveRecommendationState(c.Service.State); err != nil {
		c.Service.State.Offsets[c.Service.UserID].Items[id] = previousOffset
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

	result := c.Service.TracksByIDs(ids)

	c.Service.MU.Unlock()

	log.Printf(
		"playlists: next batch: id=%s offset=%d-%d returned=%d duration=%s",
		id,
		offset,
		end,
		len(result),
		time.Since(start),
	)

	utils.WriteJSON(w, http.StatusOK, result)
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

	feedbackCopy := make(map[string]string, len(c.Service.State.Feedback[c.Service.UserID].Items))
	for k, v := range c.Service.State.Feedback[c.Service.UserID].Items {
		feedbackCopy[k] = v
	}

	playbackCopy := make(map[string][]models.PlaybackRecord, len(c.Service.State.Playback[c.Service.UserID].Items))
	for k, v := range c.Service.State.Playback[c.Service.UserID].Items {
		playbackCopy[k] = v
	}

	c.Service.MU.RUnlock()

	ids := c.Service.Recommender.SimilarTracks(
		trackID,
		feedbackCopy,
		playbackCopy,
	)

	c.Service.MU.RLock()
	result := c.Service.TracksByIDs(ids)
	c.Service.MU.RUnlock()

	log.Printf(
		"similar: returned: track=%s count=%d duration=%s",
		trackID,
		len(result),
		time.Since(start),
	)

	utils.WriteJSON(w, http.StatusOK, result)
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

	if err := utils.DecodeJSON(w, r, &req, c.Service.MaxJSONBodySize); err != nil {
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

	if c.Service.State.Feedback[c.Service.UserID].Items == nil {
		c.Service.State.Feedback[c.Service.UserID] = models.FeedbackState{Items: make(map[string]string)}
	}

	oldValue, hadOldValue := c.Service.State.Feedback[c.Service.UserID].Items[trackID]

	if req.Value == "none" {
		delete(c.Service.State.Feedback[c.Service.UserID].Items, trackID)
	} else {
		c.Service.State.Feedback[c.Service.UserID].Items[trackID] = req.Value
	}

	// Пересобираем сессию liked, чтобы плейлист сразу отражал изменения.
	likedIDs := make([]string, 0)
	for id, v := range c.Service.State.Feedback[c.Service.UserID].Items {
		if v == "like" {
			if _, exists := c.Service.Tracks[id]; exists {
				likedIDs = append(likedIDs, id)
			}
		}
	}
	sort.Strings(likedIDs)

	if c.Service.State.Sessions[c.Service.UserID].Items == nil {
		c.Service.State.Sessions[c.Service.UserID] = models.SessionState{Items: make(map[string][]string)}
	}
	c.Service.State.Sessions[c.Service.UserID].Items["liked"] = likedIDs

	if c.Service.State.Offsets[c.Service.UserID].Items == nil {
		c.Service.State.Offsets[c.Service.UserID] = models.OffsetState{Items: make(map[string]int)}
	}
	if len(likedIDs) < c.Service.BatchSize {
		c.Service.State.Offsets[c.Service.UserID].Items["liked"] = len(likedIDs)
	} else {
		c.Service.State.Offsets[c.Service.UserID].Items["liked"] = c.Service.BatchSize
	}

	if err := services.SaveRecommendationState(c.Service.State); err != nil {
		if hadOldValue {
			c.Service.State.Feedback[c.Service.UserID].Items[trackID] = oldValue
		} else {
			delete(c.Service.State.Feedback[c.Service.UserID].Items, trackID)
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

	if err := utils.DecodeJSON(w, r, &req, c.Service.MaxJSONBodySize); err != nil {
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

	if c.Service.State.Playback[c.Service.UserID].Items == nil {
		c.Service.State.Playback[c.Service.UserID] = models.PlaybackState{Items: make(map[string][]models.PlaybackRecord)}
	}

	previous := append(
		[]models.PlaybackRecord(nil),
		c.Service.State.Playback[c.Service.UserID].Items[trackID]...,
	)

	c.Service.State.Playback[c.Service.UserID].Items[trackID] = append(
		c.Service.State.Playback[c.Service.UserID].Items[trackID],
		models.PlaybackRecord{
			Event: req.Event,
			At:    time.Now(),
		},
	)

	if err := services.SaveRecommendationState(c.Service.State); err != nil {
		c.Service.State.Playback[c.Service.UserID].Items[trackID] = previous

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
		len(c.Service.State.Playback[c.Service.UserID].Items[trackID]),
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

func (c *Controller) GetFeedback(w http.ResponseWriter, r *http.Request) {
	c.Service.MU.RLock()
	defer c.Service.MU.RUnlock()

	fb := c.Service.State.Feedback[c.Service.UserID].Items
	if fb == nil {
		utils.WriteJSON(w, http.StatusOK, map[string]string{})
		return
	}
	utils.WriteJSON(w, http.StatusOK, fb)
}
