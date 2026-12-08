package controllers

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/netrabbit-off/rabbit-hole/internal/repository"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

type Controller struct {
	repo    *repository.Repository
	baseURL string
}

func NewController(repo *repository.Repository, baseURL string) *Controller {
	return &Controller{repo: repo, baseURL: baseURL}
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
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

func (c *Controller) GetFilesHandler(w http.ResponseWriter, r *http.Request) {
	res, err := json.Marshal(map[string]any{"error": false, "data": c.repo.GetFiles()})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

// UploadRequestHandler — выдаёт presigned PUT на S3.
func (c *Controller) UploadRequestHandler(w http.ResponseWriter, r *http.Request) {
	fileReq := &models.FileRequest{}
	if err := json.NewDecoder(r.Body).Decode(fileReq); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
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
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write(res)
		return
	}

	id := uuid.NewString()
	if err := c.repo.CreateFile(id, fileReq.Name, fileReq.Path, "file", fileReq.Size); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	uploadURL, err := c.repo.GetUploadURL(id, "application/octet-stream")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	res, err := json.Marshal(&models.FileResponse{
		FileID:    id,
		UploadURL: uploadURL,                   // presigned PUT
		ObjectKey: fileReq.Path + fileReq.Name, // = Path + Name
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

// UploadConfirmHandler — S3 уже принял файл, клиент сообщает об успехе.
// Здесь можно обновить Size, если фактический размер отличается от запрошенного.
func (c *Controller) UploadConfirmHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// UploadHandler больше не нужен — заливка идёт напрямую в S3.
// Оставлен как заглушка, чтобы роуты не 404-или.
func (c *Controller) UploadHandler(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "upload via presigned URL only", http.StatusGone)
}

func (c *Controller) CreateFolderHandler(w http.ResponseWriter, r *http.Request) {
	id := uuid.NewString()

	var file *models.File
	if err := json.NewDecoder(r.Body).Decode(&file); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	file.ID = id

	if err := c.repo.CreateFile(id, file.Name, file.Path, "folder", 0); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	res, err := json.Marshal(map[string]string{"id": file.ID})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

// GetFileRequestHandler — выдаёт presigned GET на S3.
func (c *Controller) GetFileRequestHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	downloadURL, err := c.repo.GetDownloadURL(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	res, err := json.Marshal(&models.DownloadResponse{DownloadURL: downloadURL})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(res)
}

func (c *Controller) GetPublicFileHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	file, err := c.repo.GetFile(id)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(err.Error()))
		return
	}

	if !file.IsPublic {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("not found"))
		return
	}

	downloadURL, err := c.repo.GetDownloadURL(id)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("not found"))
		return
	}

	http.Redirect(w, r, downloadURL, http.StatusFound)
}

func (c *Controller) RenameFileHandler(w http.ResponseWriter, r *http.Request) {
	var body *models.File
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	file, err := c.repo.GetFile(body.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	if err := c.repo.RenameItem(file.ID, body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Controller) ToggleIsPublicHandler(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	file, err := c.repo.GetFile(id)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("not found"))
		return
	}

	if err := c.repo.SetIsPublic(id, !file.IsPublic); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (c *Controller) MoveHandler(w http.ResponseWriter, r *http.Request) {
	var body *models.File
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := c.repo.MoveItem(body.ID, body.Path); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Controller) DeleteFileHandler(w http.ResponseWriter, r *http.Request) {
	var body *models.File
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	file, err := c.repo.GetFile(body.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	if err := c.repo.DeleteItem(file.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
