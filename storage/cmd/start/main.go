package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/joho/godotenv"
	"github.com/netrabbit-off/rabbit-hole/internal/controllers"
	"github.com/netrabbit-off/rabbit-hole/internal/middleware"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

func main() {
	// .env не обязателен: в проде переменные обычно заданы окружением.
	if err := godotenv.Load(); err != nil {
		log.Printf("[env] .env not loaded: %v (using process env)", err)
	}

	keyID := mustEnv("S3_KEY_ID")
	secret := mustEnv("S3_SECRET")
	bucket := mustEnv("S3_BUCKET")
	region := envOr("S3_REGION", "ru-central1")
	endpoint := envOr("S3_ENDPOINT", "https://storage.yandexcloud.net")

	baseURL := mustEnv("BASE_URL")
	port := envOr("PORT", "8088")

	r := chi.NewRouter()
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"https://*", "http://*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	cfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(keyID, secret, ""),
	}
	s3Client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})

	repo := repository.NewRepository(
		map[string]*models.File{},
		s3Client,
		bucket,
	)
	controller := controllers.NewController(repo, baseURL)

	r.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
		res, err := json.Marshal(repo.DB)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Write(res)
	})
	// Под auth (middleware проверяет пользователя):
	r.Group(func(r chi.Router) {
		r.Use(middleware.AuthMiddleware)
		r.Get("/folders/{id}/download/zip/request", controller.FolderZipRequestHandler)

		r.Get("/storage", controller.GetStorageHandler)

		r.Get("/files", controller.GetFilesHandler)
		r.Get("/folders/{id}/download/zip", controller.DownloadFolderZipHandler)
		r.Get("/files/{id}/download/request", controller.GetFileRequestHandler)

		r.Put("/upload", controller.UploadHandler)
		r.Post("/upload/confirm", controller.UploadConfirmHandler)
		r.Post("/upload/request", controller.UploadRequestHandler)

		r.Post("/move", controller.MoveHandler)
		r.Post("/rename", controller.RenameFileHandler)
		r.Post("/delete", controller.DeleteFileHandler)
		r.Post("/create_folder", controller.CreateFolderHandler)
		r.Get("/toggle_public/{id}", controller.ToggleIsPublicHandler)
	})

	r.Get("/public/files/{id}", controller.GetPublicFileHandler)

	// Без auth — работает по подписанному токену в query.
	r.Get("/folders/{id}/download/zip", controller.DownloadFolderZipHandler)
	log.Printf("[main] listening on :%s bucket=%q endpoint=%q", port, bucket, endpoint)
	if err := http.ListenAndServe(":"+port, r); err != nil {
		log.Fatalf("[main] server error: %v", err)
	}
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("[env] required variable %s is not set", key)
	}
	return v
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
