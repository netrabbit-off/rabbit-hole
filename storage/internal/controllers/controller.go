package controllers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

type Controller struct {
	repo *repository.Repository
}

func NewController(repo *repository.Repository) *Controller {
	return &Controller{repo: repo}
}

func (c *Controller) GetStorageHandler(w http.ResponseWriter, r *http.Request) {
	total := int64(10 * 1024 * 1024)
	used := int64(0)
	for _, i := range c.repo.GetFiles() {
		used += i.Size
	}
	free := total - used

	res, _ := json.Marshal(map[string]any{
		"total": total,
		"used":  used,
		"free":  free,
	})

	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

func (c *Controller) GetFilesHandler(w http.ResponseWriter, r *http.Request) {
	if res, err := json.Marshal(map[string]any{"error": false, "data": c.repo.GetFiles()}); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(res))
	}
}

func (c *Controller) UploadRequestHandler(w http.ResponseWriter, r *http.Request) {
	fileReq := &models.FileRequest{}
	if err := json.NewDecoder(r.Body).Decode(&fileReq); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("Error"))
	}

	total := int64(10 * 1024 * 1024)
	used := int64(0)
	for _, i := range c.repo.GetFiles() {
		used += i.Size
	}
	free := total - used

	if fileReq.Size > free {
		res, _ := json.Marshal(map[string]string{
			"error":   "storage_full",
			"message": "Недостаточно места в хранилище",
		})
		w.WriteHeader(http.StatusBadRequest)
		w.Write(res)
		return
	}

	id := uuid.NewString()
	// save file in database
	if err := c.repo.CreateFile(id, fileReq.Name, fileReq.Path, "file", fileReq.Size); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	res, err := json.Marshal(&models.FileResponse{
		FileID:    id,
		UploadURL: fmt.Sprintf("http://77.91.66.163:8088/upload?id=%v", url.QueryEscape(id)),
		ObjectKey: "cloud/data/" + id,
	})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) UploadConfirmHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (c *Controller) UploadHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	fileId := r.URL.Query().Get("id")
	if fileId == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}

	// читаем тело целиком в файл ./data/<fileId>
	dst, err := os.Create(filepath.Join("./data", fileId))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, r.Body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (c *Controller) CreateFolderHandler(w http.ResponseWriter, r *http.Request) {
	id := uuid.NewString()
	// form file object
	var file *models.File
	if err := json.NewDecoder(r.Body).Decode(&file); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(err.Error()))
		return
	}
	file.ID = id

	// save file in database
	if err := c.repo.CreateFile(id, file.Name, file.Path, "folder", 0); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	// form response content
	res, err := json.Marshal(map[string]string{"id": file.ID})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) GetFileRequestHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	res, _ := json.Marshal(&models.DownloadResponse{
		DownloadURL: fmt.Sprintf("http://77.91.66.163:8088/files/%v/download", url.QueryEscape(id)),
	})
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(res))
}

func (c *Controller) GetFileHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	http.ServeFile(w, r, "data/"+id)
}

func (c *Controller) RenameFileHandler(w http.ResponseWriter, r *http.Request) {
	var file *models.File
	if err := json.NewDecoder(r.Body).Decode(&file); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(err.Error()))
		return
	}
	newFilename := file.Name

	file, err := c.repo.GetFile(file.ID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	c.repo.RenameItem(file.ID, newFilename)
	w.WriteHeader(http.StatusNoContent)
}

func (c *Controller) MoveHandler(w http.ResponseWriter, r *http.Request) {
	var file *models.File
	if err := json.NewDecoder(r.Body).Decode(&file); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(err.Error()))
	}
	if err := c.repo.MoveItem(file.ID, file.Path); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Controller) DeleteFileHandler(w http.ResponseWriter, r *http.Request) {
	var file *models.File
	if err := json.NewDecoder(r.Body).Decode(&file); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(err.Error()))
		return
	}
	file, err := c.repo.GetFile(file.ID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	if err := c.repo.DeleteItem(file.ID); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	w.WriteHeader(http.StatusNoContent)
	return
}
