package main

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/netrabbit-off/rabbit-hole/internal/controllers"
	"github.com/netrabbit-off/rabbit-hole/internal/repositories"
	"github.com/netrabbit-off/rabbit-hole/internal/services"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

func main() {
	MusicDir := filepath.Join(os.Getenv("HOME"), "disk", "Music")

	const (
		port      = ":8090"
		serverURL = "http://127.0.0.1:8090"
		userID    = "demo-user"

		batchSize       = 50
		maxJSONBodySize = 1 << 20 // 1 MB

		DBPath              = "data/musya.db"
		MaxPlaybackPerTrack = 50
	)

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

	// 1. Готовим директорию под БД (если нет).
	if err := os.MkdirAll(filepath.Dir(DBPath), 0o755); err != nil {
		log.Fatalf("startup: create data dir: %v", err)
	}

	// 2. Открываем репозиторий (SQLite, WAL, миграции).
	repo, err := repositories.NewSQLiteStateRepository(DBPath, MaxPlaybackPerTrack)
	if err != nil {
		log.Fatalf("startup: init state repo: %v", err)
	}
	defer func() {
		if err := repo.Close(); err != nil {
			log.Printf("shutdown: close repo: %v", err)
		}
	}()

	log.Printf("startup: state repository opened: path=%s", DBPath)

	service, err := services.NewService(repo, serverURL, maxJSONBodySize, batchSize, userID)
	controller := controllers.NewController(service)
	if err != nil {
		log.Fatalf("startup: cannot initialize Musya: %v", err)
	}

	log.Printf("startup: library tracks=%d", len(service.Tracks))
	log.Printf("startup: clusters=%d", len(service.Recommender.Clusters))
	log.Printf("startup: playlists=%d", len(service.Playlists))

	var missingFiles int

	for id, track := range service.Tracks {
		// normalization and checking for available tracks
		path, err := utils.AudioPath(track.File)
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
		len(service.Tracks),
		missingFiles,
	)

	httpServer := &http.Server{
		Addr:              port,
		Handler:           controller.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("server: listening on %s", port)
	log.Printf("server: public URL %s", serverURL)

	if err := httpServer.ListenAndServe(); err != nil &&
		!errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server: failed: %v", err)
	}
}
