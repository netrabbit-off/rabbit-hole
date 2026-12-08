package models

type File struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Owner      string `json:"owner"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modifiedAt"`
	Content    string `json:"content"`
	Type       string `json:"type"`
	IsPublic   bool   `json:"is_public"`
}

type FileRequest struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Path string `json:"path"`
	Mime string `json:"mime"`
}

type FileResponse struct {
	FileID    string `json:"file_id"`
	UploadURL string `json:"upload_url"`
	ObjectKey string `json:"object_key"`
}

type DownloadResponse struct {
	DownloadURL string `json:"download_url"`
}
