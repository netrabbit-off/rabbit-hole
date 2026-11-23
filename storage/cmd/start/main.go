package main

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/netrabbit-off/rabbit-hole/internal/controllers"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

func main() {
	r := chi.NewRouter()
	r.Use(cors.Handler(cors.Options{
		// AllowedOrigins:   []string{"https://foo.com"}, // Use this to allow specific origin hosts
		AllowedOrigins: []string{"https://*", "http://*"},
		// AllowOriginFunc:  func(r *http.Request, origin string) bool { return true },
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: false,
		MaxAge:           300, // Maximum value not ignored by any of major browsers
	}))
	// r.Use(middleware.AuthMiddleware)

	repo := repository.NewRepository(map[string]*models.File{})
	controller := controllers.NewController(repo)

	r.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
		res, err := json.Marshal(repo.DB)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(err.Error()))
			return
		}
		w.Write(res)
	})

	r.Get("/storage", controller.GetStorageHandler)

	r.Get("/files", controller.GetFilesHandler)
	r.Get("/files/{id}/download/request", controller.GetFileRequestHandler)
	r.Get("/files/{id}/download", controller.GetFileHandler)

	r.Put("/upload", controller.UploadHandler)
	r.Post("/upload/confirm", controller.UploadConfirmHandler)
	r.Post("/upload/request", controller.UploadRequestHandler)

	r.Post("/move", controller.MoveHandler)
	r.Post("/rename", controller.RenameFileHandler)
	r.Post("/delete", controller.DeleteFileHandler)

	r.Post("/create_folder", controller.CreateFolderHandler)

	http.ListenAndServe(":8088", r)
}
