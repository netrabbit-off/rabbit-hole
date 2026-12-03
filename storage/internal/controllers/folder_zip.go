package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	zipstream "github.com/netrabbit-off/rabbit-hole/internal/zip_stream"
	"github.com/netrabbit-off/rabbit-hole/pkg/helpers"
)

// DownloadFolderZipHandler — GET /folders/{id}/download/zip
//
// Стримит папку как ZIP с точным Content-Length.
// Проход 1: HeadObject всех файлов → реальные размеры → ZIP64? → Content-Length.
// Проход 2: Store + data descriptors, CRC на лету, central directory в конце.
func (c *Controller) DownloadFolderZipHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	token := r.URL.Query().Get("token")
	expires := r.URL.Query().Get("expires")

	if token != "" || expires != "" {
		// Режим подписанной ссылки: Authorization не нужен.
		if !helpers.ValidateZipToken(id, token, expires) {
			log.Printf("[zip][ERROR] invalid token id=%q", id)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	} else {
		// Fallback: прямой вызов (например, curl с Authorization).
		// Если auth-middleware уже проверила пользователя — ок.
		// Если нет — здесь можно проверить владельца папки.
		folder, err := c.repo.GetFile(id)
		if err != nil || folder.Type != "folder" {
			http.Error(w, "folder not found", http.StatusNotFound)
			return
		}
	}
	log.Printf("[zip] start id=%q", id)

	folder, err := c.repo.GetFile(id)
	if err != nil {
		http.Error(w, "folder not found", http.StatusNotFound)
		return
	}
	if folder.Type != "folder" {
		http.Error(w, "not a folder", http.StatusBadRequest)
		return
	}

	// Проход 1: фиксируем список детей и реальные размеры из S3.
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

	// Решение о ZIP64 и точный Content-Length.
	plan := zipstream.BuildPlan(files, totalSize)
	log.Printf("[zip] id=%q files=%d total=%d zip64=%v content_length=%d",
		id, len(files), totalSize, plan.Zip64, plan.ContentLength)

	// Заголовки.
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, sanitizeFilename(folder.Name)))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", plan.ContentLength))

	// Проход 2: стриминг.
	zw := zipstream.NewWriter(w, plan)
	counter := &countingWriter{w: w}

	ctx := r.Context()
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			log.Printf("[zip] client gone id=%q: %v", id, err)
			return
		}
		body, err := c.repo.OpenObject(ctx, f.Key)
		if err != nil {
			log.Printf("[zip][ERROR] open key=%q: %v", f.Key, err)
			// Заголовки уже отправлены — прерываем соединение,
			// клиент получит "transfer closed" (громкий отказ).
			panic(http.ErrAbortHandler)
		}
		entryName := f.RelPath
		if f.IsDir {
			entryName += "/"
		}
		if err := zw.AddEntry(entryName, f.Size, body); err != nil {
			body.Close()
			log.Printf("[zip][ERROR] add entry=%q: %v", entryName, err)
			panic(http.ErrAbortHandler)
		}
		body.Close()
	}

	if err := zw.Close(); err != nil {
		log.Printf("[zip][ERROR] close id=%q: %v", id, err)
		panic(http.ErrAbortHandler)
	}

	written := counter.n + int64(plan.ContentLength-counter.n) // writer сам считает; см. ниже
	_ = written
	// Сверка фактического размера с задекларированным.
	if actual := zw.Written(); actual != plan.ContentLength {
		log.Printf("[zip][ALERT] size mismatch id=%q declared=%d actual=%d diff=%d",
			id, plan.ContentLength, actual, actual-plan.ContentLength)
	}
	log.Printf("[zip] done id=%q", id)
}

// FolderZipRequestHandler — GET /folders/{id}/download/zip/request
// Возвращает подписанный URL на скачивание ZIP. Auth проверяется здесь
// (middleware), сам URL работает без Authorization.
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

// countingWriter — на будущее, если понадобится считать байты на уровне HTTP.
type countingWriter struct {
	w http.ResponseWriter
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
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

var (
	_ = context.Background
	_ = io.Copy
	_ = time.Now
)
