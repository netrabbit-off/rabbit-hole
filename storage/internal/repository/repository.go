package repository

import (
	"errors"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/netrabbit-off/rabbit-hole/pkg/helpers"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

type Repository struct {
	DB map[string]*models.File
}

func NewRepository(db map[string]*models.File) *Repository {
	return &Repository{DB: db}
}

func (r *Repository) GetFiles() []*models.File {
	files := slices.Collect(maps.Values(r.DB))
	return files
}

func (r *Repository) CreateFile(id string, fileName string, path string, fileType string, size int64) error {
	r.DB[id] = &models.File{
		ID:    id,
		Name:  fileName,
		Path:  path,
		Owner: "root",
		Size:  size,
		Type:  fileType,
	}
	return nil
}

func (r *Repository) GetFile(id string) (*models.File, error) {
	if res := r.DB[id]; res != nil {
		return res, nil
	}
	return nil, errors.New("not found")
}

func (r *Repository) DeleteItem(id string) error {
	item := r.DB[id]
	delete(r.DB, id)

	if item.Type == "file" {
		err := helpers.DeleteFile(id)
		if err != nil {
			return err
		}
		return nil
	}

	files := r.GetFiles()
	for _, i := range files {
		if i.Path == item.Path+item.Name+"/" {
			r.DeleteItem(i.ID)
		}
	}

	return nil
}

func (r *Repository) RenameItem(id string, newFilename string) {
	log.Println("RenameItem called:", id, newFilename)
	item := r.DB[id]
	itemName := item.Name
	r.DB[id].Name = newFilename
	if item.Type == "file" {
		return
	}

	// FIX: у детей path хранится без хвостового слеша ("/122"), а не "/122/".
	// Поэтому oldPrefix/newPrefix — без добавления "/".
	oldPrefix := item.Path + itemName
	newPrefix := item.Path + newFilename

	files := r.GetFiles()
	log.Println("  files count:", len(files))
	for _, i := range files {
		log.Println(i.Path, oldPrefix, newPrefix)
		// FIX: точное совпадение или граница сегмента (oldPrefix + "/"),
		// чтобы "/1222" не считался ребёнком "/122".
		if i.Path == oldPrefix {
			r.DB[i.ID].Path = newPrefix
		} else if strings.HasPrefix(i.Path, oldPrefix+"/") {
			r.DB[i.ID].Path = newPrefix + strings.TrimPrefix(i.Path, oldPrefix)
		}
	}
}

func (r *Repository) MoveItem(id string, newPath string) error {
	log.Println("MoveItem called:", id, newPath)
	item := r.DB[id]
	itemPath := item.Path
	oldFullPath := itemPath + item.Name // FIX: без хвостового
	r.DB[id].Path = newPath
	if item.Type == "file" {
		return nil
	}

	newFullPath := newPath + item.Name // FIX: без хвостового

	files := r.GetFiles()
	log.Println("  files count:", len(files))
	for _, i := range files {
		log.Println(i.Path, oldFullPath, newFullPath)
		if i.Path == oldFullPath {
			r.DB[i.ID].Path = newFullPath
		} else if strings.HasPrefix(i.Path, oldFullPath+"/") {
			r.DB[i.ID].Path = newFullPath + strings.TrimPrefix(i.Path, oldFullPath)
		}
	}

	return nil
}
