package controllers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	zipstream "github.com/netrabbit-off/rabbit-hole/internal/zip_stream"
	"github.com/netrabbit-off/rabbit-hole/pkg/helpers"
)

func (c *Controller) DownloadFolderZipHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	folder, err := c.repo.GetFile(id)
	if err != nil || folder.Type != "folder" {
		http.Error(w, "folder not found", http.StatusNotFound)
		return
	}

	token := r.URL.Query().Get("token")
	expires := r.URL.Query().Get("expires")
	if token != "" || expires != "" {
		if !helpers.ValidateZipToken(id, token, expires) {
			log.Printf("[zip][ERROR] invalid token id=%q", id)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	// Fallback (без токена): auth-middleware уже проверила пользователя.

	log.Printf("[zip] start id=%q", id)

	files, totalSize, err := c.repo.PrepareFolderZip(r.Context(), folder)
	if err != nil {
		log.Printf("[zip] prepare err id=%q: %v", id, err)
		switch {
		case errors.Is(err, repository.ErrZipTooLarge):
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		case errors.Is(err, repository.ErrZipFileGone):
			http.Error(w, err.Error(), http.StatusGone)
		default:
			http.Error(w, "prepare failed", http.StatusInternalServerError)
		}
		return
	}

	plan := zipstream.BuildPlan(files, totalSize)
	log.Printf("[zip] id=%q files=%d total=%d zip64=%v content_length=%d",
		id, len(files), totalSize, plan.Zip64, plan.ContentLength)

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, sanitizeFilename(folder.Name)))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", plan.ContentLength))

	zw := zipstream.NewWriter(w, plan)
	ctx := r.Context()
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			log.Printf("[zip] client gone id=%q: %v", id, err)
			return
		}

		if f.IsDir {
			if err := zw.AddEntry(f.RelPath, 0, nil); err != nil {
				log.Printf("[zip][ERROR] add dir=%q: %v", f.RelPath, err)
				panic(http.ErrAbortHandler)
			}
			continue
		}

		body, err := c.repo.OpenObject(ctx, f.Key)
		if err != nil {
			log.Printf("[zip][ERROR] open key=%q: %v", f.Key, err)
			panic(http.ErrAbortHandler)
		}
		if err := zw.AddEntry(f.RelPath, f.Size, body); err != nil {
			body.Close()
			log.Printf("[zip][ERROR] add file=%q: %v", f.RelPath, err)
			panic(http.ErrAbortHandler)
		}
		body.Close()
	}

	if err := zw.Close(); err != nil {
		log.Printf("[zip][ERROR] close id=%q: %v", id, err)
		panic(http.ErrAbortHandler)
	}

	if actual := zw.Written(); actual != plan.ContentLength {
		log.Printf("[zip][ALERT] size mismatch id=%q declared=%d actual=%d diff=%d",
			id, plan.ContentLength, actual, actual-plan.ContentLength)
	}
	log.Printf("[zip] done id=%q", id)
}

func (c *Controller) FolderZipRequestHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	log.Printf("[zip-request] start id=%q", id)

	folder, err := c.repo.GetFile(id)
	if err != nil || folder.Type != "folder" {
		http.Error(w, "folder not found", http.StatusNotFound)
		return
	}

	expires := time.Now().Add(15 * time.Minute).Unix()
	token := helpers.SignZipToken(id, expires)

	downloadURL := fmt.Sprintf("%s/folders/%s/download/zip?token=%s&expires=%d",
		c.baseURL, id, token, expires)

	res, _ := json.Marshal(map[string]string{"download_url": downloadURL})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(res)
	log.Printf("[zip-request] ok id=%q", id)
}

func sanitizeFilename(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			out = append(out, '_')
		default:
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return "folder"
	}
	return string(out)
}
