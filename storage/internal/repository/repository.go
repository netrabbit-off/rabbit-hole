package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

type Repository struct {
	DB     map[string]*models.File
	S3     *s3.Client
	Bucket string
	// PresignTTL — сколько живёт signed link.
	PresignTTL time.Duration
}

func NewRepository(db map[string]*models.File, s3Client *s3.Client, bucket string) *Repository {
	log.Printf("[repo] NewRepository bucket=%q presign_ttl=%s", bucket, 15*time.Minute)
	return &Repository{
		DB:         db,
		S3:         s3Client,
		Bucket:     bucket,
		PresignTTL: 15 * time.Minute,
	}
}

// --- ключи и пути ---

// normalizePath приводит Path к виду "/" или "/a/b/" (с хвостовым слэшем).
// В DB Path всегда хранится в этом виде — это инвариант.
func normalizePath(p string) string {
	if p == "" || p == "/" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// s3Key — ключ объекта в бакете: без ведущего "/", с разделителем между Path и Name.
// Path в DB уже нормализован (с хвостовым "/"), поэтому склейка корректна.
//
//	"/"        + "a.jpg"  → "a.jpg"
//	"/123/"    + "a.jpg"  → "123/a.jpg"
//	"/123/1234/"+ "a.jpg" → "123/1234/a.jpg"
func (r *Repository) s3Key(item *models.File) string {
	return strings.TrimPrefix(item.Path+item.Name, "/")
}

// s3KeyFor — то же, но для произвольной пары path/name (path нормализуется).
func (r *Repository) s3KeyFor(path, name string) string {
	return strings.TrimPrefix(normalizePath(path)+name, "/")
}

// --- логи ---

func (r *Repository) logS3(op, key string, start time.Time, err error) {
	dur := time.Since(start)
	if err != nil {
		log.Printf("[S3][ERROR] op=%s bucket=%q key=%q dur=%s err=%v",
			op, r.Bucket, key, dur, err)
		return
	}
	log.Printf("[S3][OK] op=%s bucket=%q key=%q dur=%s", op, r.Bucket, key, dur)
}

func (r *Repository) logS3Batch(op string, keys []string, start time.Time, err error) {
	dur := time.Since(start)
	if err != nil {
		log.Printf("[S3][ERROR] op=%s bucket=%q keys=%d dur=%s err=%v",
			op, r.Bucket, len(keys), dur, err)
		return
	}
	log.Printf("[S3][OK] op=%s bucket=%q keys=%d dur=%s", op, r.Bucket, len(keys), dur)
}

func (r *Repository) logDB(op string, item *models.File) {
	log.Printf("[DB] op=%s id=%q name=%q path=%q type=%q size=%d s3key=%q",
		op, item.ID, item.Name, item.Path, item.Type, item.Size, r.s3Key(item))
}

// --- CRUD ---

func (r *Repository) GetFiles() []*models.File {
	return slices.Collect(maps.Values(r.DB))
}

func (r *Repository) SetIsPublic(id string, newValue bool) error {
	r.DB[id].IsPublic = newValue
	return nil
}

func (r *Repository) CreateFile(id, fileName, path, fileType string, size int64) error {
	if _, exists := r.DB[id]; exists {
		return fmt.Errorf("file with id %q already exists", id)
	}
	f := &models.File{
		ID:       id,
		Name:     fileName,
		Path:     normalizePath(path), // инвариант: с хвостовым "/"
		Owner:    "root",
		Size:     size,
		Type:     fileType,
		IsPublic: false, // по дефолту файл приватен
	}
	r.DB[id] = f
	r.logDB("CreateFile", f)
	// Объект в S3 НЕ создаём: клиент зальёт через presigned PUT (или прокси).
	return nil
}

func (r *Repository) GetFile(id string) (*models.File, error) {
	if res := r.DB[id]; res != nil {
		return res, nil
	}
	log.Printf("[DB][ERROR] op=GetFile id=%q not found", id)
	return nil, errors.New("not found")
}

// PutObject — заливает тело в S3 под ключом s3Key(item). Для режима-прокси.
func (r *Repository) PutObject(id string, body io.Reader, contentType string) error {
	item, err := r.GetFile(id)
	if err != nil {
		return err
	}
	if item.Type != "file" {
		log.Printf("[S3][PutObject][ERROR] id=%q not a file (type=%q)", id, item.Type)
		return errors.New("not a file")
	}
	key := r.s3Key(item)
	input := &s3.PutObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
		Body:   body,
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	log.Printf("[S3][PutObject] start id=%q key=%q ct=%q", id, key, contentType)
	start := time.Now()
	_, err = r.S3.PutObject(context.Background(), input)
	r.logS3("PutObject", key, start, err)
	return err
}

// GetObject — читает объект из S3. Для режима-прокси.
func (r *Repository) GetObject(id string) (io.ReadCloser, string, int64, error) {
	item, err := r.GetFile(id)
	if err != nil {
		return nil, "", 0, err
	}
	key := r.s3Key(item)
	log.Printf("[S3][GetObject] start id=%q key=%q", id, key)
	start := time.Now()
	out, err := r.S3.GetObject(context.Background(), &s3.GetObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
	})
	r.logS3("GetObject", key, start, err)
	if err != nil {
		return nil, "", 0, fmt.Errorf("s3 get: %w", err)
	}
	size := int64(0)
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	ct := ""
	if out.ContentType != nil {
		ct = *out.ContentType
	}
	log.Printf("[S3][GetObject] ok id=%q key=%q size=%d ct=%q", id, key, size, ct)
	return out.Body, ct, size, nil
}

// GetDownloadURL — signed GET link на объект.
func (r *Repository) GetDownloadURL(id string) (string, error) {
	item, err := r.GetFile(id)
	if err != nil {
		return "", err
	}
	if item.Type != "file" {
		log.Printf("[presign][GET][ERROR] id=%q not a file", id)
		return "", errors.New("not a file")
	}
	key := r.s3Key(item)
	log.Printf("[presign][GET] start id=%q key=%q ttl=%s", id, key, r.PresignTTL)

	presign := s3.NewPresignClient(r.S3)
	req, err := presign.PresignGetObject(context.Background(), &s3.GetObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(r.PresignTTL))
	if err != nil {
		log.Printf("[presign][GET][ERROR] id=%q key=%q err=%v", id, key, err)
		return "", fmt.Errorf("presign get: %w", err)
	}
	log.Printf("[presign][GET] ok id=%q key=%q url=%s", id, key, req.URL)
	return req.URL, nil
}

// GetUploadURL — signed PUT link. ContentType НЕ подписываем,
// чтобы клиент не получал 403 SignatureDoesNotMatch.
func (r *Repository) GetUploadURL(id string, contentType string) (string, error) {
	item, err := r.GetFile(id)
	if err != nil {
		return "", err
	}
	if item.Type != "file" {
		log.Printf("[presign][PUT][ERROR] id=%q not a file", id)
		return "", errors.New("not a file")
	}
	key := r.s3Key(item)
	log.Printf("[presign][PUT] start id=%q key=%q ttl=%s (contentType ignored: %q)",
		id, key, r.PresignTTL, contentType)

	presign := s3.NewPresignClient(r.S3)
	req, err := presign.PresignPutObject(context.Background(), &s3.PutObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
		// ContentType намеренно не передаём.
	}, s3.WithPresignExpires(r.PresignTTL))
	if err != nil {
		log.Printf("[presign][PUT][ERROR] id=%q key=%q err=%v", id, key, err)
		return "", fmt.Errorf("presign put: %w", err)
	}
	log.Printf("[presign][PUT] ok id=%q key=%q url=%s", id, key, req.URL)
	return req.URL, nil
}

// DeleteItem удаляет запись из БД и объекты в S3.
func (r *Repository) DeleteItem(id string) error {
	item := r.DB[id]
	if item == nil {
		log.Printf("[DB][DeleteItem][ERROR] id=%q not found", id)
		return errors.New("not found")
	}
	r.logDB("DeleteItem", item)

	if item.Type == "file" {
		return r.deleteFileObject(item)
	}

	// Папка: собираем всех детей по префиксу s3Key(item)+"/".
	prefix := r.s3Key(item) + "/"
	var idsToDelete []string
	for cid, c := range r.DB {
		if strings.HasPrefix(r.s3Key(c), prefix) {
			idsToDelete = append(idsToDelete, cid)
		}
	}
	idsToDelete = append(idsToDelete, id)
	log.Printf("[DB] op=DeleteItem:children count=%d ids=%v", len(idsToDelete), idsToDelete)

	var objects []types.ObjectIdentifier
	var keys []string
	for _, did := range idsToDelete {
		if it := r.DB[did]; it != nil && it.Type == "file" {
			k := r.s3Key(it)
			objects = append(objects, types.ObjectIdentifier{Key: aws.String(k)})
			keys = append(keys, k)
		}
	}
	// Плюс "маркер" папки, если он есть (пустой объект под ключом s3Key(item)+"/").
	markerKey := r.s3Key(item) + "/"
	objects = append(objects, types.ObjectIdentifier{Key: aws.String(markerKey)})
	keys = append(keys, markerKey)

	if err := r.deleteObjects(keys, objects); err != nil {
		return err
	}
	for _, did := range idsToDelete {
		delete(r.DB, did)
	}
	log.Printf("[DB] op=DeleteItem done deleted=%d", len(idsToDelete))
	return nil
}

func (r *Repository) deleteFileObject(item *models.File) error {
	key := r.s3Key(item)
	start := time.Now()
	_, err := r.S3.DeleteObject(context.Background(), &s3.DeleteObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
	})
	r.logS3("DeleteObject", key, start, err)
	if err != nil {
		return fmt.Errorf("s3 delete object: %w", err)
	}
	delete(r.DB, item.ID)
	log.Printf("[DB] op=DeleteItem deleted id=%q", item.ID)
	return nil
}

func (r *Repository) deleteObjects(keys []string, objects []types.ObjectIdentifier) error {
	if len(objects) == 0 {
		log.Printf("[S3][DeleteObjects] skip: no objects")
		return nil
	}
	const chunk = 1000
	for i := 0; i < len(objects); i += chunk {
		end := i + chunk
		if end > len(objects) {
			end = len(objects)
		}
		chunkKeys := keys[i:end]
		log.Printf("[S3][DeleteObjects] chunk=%d..%d keys=%v", i, end, chunkKeys)
		start := time.Now()
		_, err := r.S3.DeleteObjects(context.Background(), &s3.DeleteObjectsInput{
			Bucket: aws.String(r.Bucket),
			Delete: &types.Delete{Objects: objects[i:end]},
		})
		r.logS3Batch("DeleteObjects", chunkKeys, start, err)
		if err != nil {
			return fmt.Errorf("s3 delete objects: %w", err)
		}
	}
	return nil
}

// --- rename / move ---

// RenameItem — copy + delete для файлов, пересчёт префиксов для детей папки.
func (r *Repository) RenameItem(id string, newFilename string) error {
	log.Printf("[DB][RenameItem] start id=%q newName=%q", id, newFilename)
	item := r.DB[id]
	if item == nil {
		log.Printf("[DB][RenameItem][ERROR] id=%q not found", id)
		return errors.New("not found")
	}
	if item.Name == newFilename {
		log.Printf("[DB][RenameItem] id=%q same name, skip", id)
		return nil
	}

	if item.Type == "file" {
		oldKey := r.s3Key(item)
		item.Name = newFilename
		newKey := r.s3Key(item)
		if oldKey == newKey {
			log.Printf("[DB][RenameItem] id=%q same key after rename, skip", id)
			return nil
		}
		if err := r.copyObject(oldKey, newKey); err != nil {
			item.Name = "" // откат
			return err
		}
		if err := r.deleteObject(oldKey); err != nil {
			return err
		}
		log.Printf("[DB][RenameItem] file done id=%q name=%q", id, newFilename)
		return nil
	}

	// Папка: префиксы в нормализованном виде (с хвостовым "/").
	oldPrefix := normalizePath(item.Path + item.Name)
	newPrefix := normalizePath(item.Path + newFilename)
	log.Printf("[DB][RenameItem] folder oldPrefix=%q newPrefix=%q", oldPrefix, newPrefix)

	if err := r.rewriteChildren(item, oldPrefix, newPrefix, func(c *models.File, oldPath string) string {
		return newPrefix + strings.TrimPrefix(c.Path, oldPrefix)
	}); err != nil {
		return err
	}
	item.Name = newFilename
	log.Printf("[DB][RenameItem] folder done id=%q name=%q", id, newFilename)
	return nil
}

// MoveItem — перенос. Аналогично RenameItem, но меняется Path.
func (r *Repository) MoveItem(id string, newPath string) error {
	log.Printf("[DB][MoveItem] start id=%q newPath=%q", id, newPath)
	item := r.DB[id]
	if item == nil {
		log.Printf("[DB][MoveItem][ERROR] id=%q not found", id)
		return errors.New("not found")
	}
	newPathNorm := normalizePath(newPath)
	if item.Path == newPathNorm {
		log.Printf("[DB][MoveItem] id=%q same path, skip", id)
		return nil
	}

	if item.Type == "file" {
		oldKey := r.s3Key(item)
		item.Path = newPathNorm
		newKey := r.s3Key(item)
		if oldKey == newKey {
			log.Printf("[DB][MoveItem] id=%q same key after move, skip", id)
			return nil
		}
		if err := r.copyObject(oldKey, newKey); err != nil {
			item.Path = "/" // откат
			return err
		}
		if err := r.deleteObject(oldKey); err != nil {
			return err
		}
		log.Printf("[DB][MoveItem] file done id=%q path=%q", id, newPathNorm)
		return nil
	}

	oldFullPath := normalizePath(item.Path + item.Name)
	newFullPath := normalizePath(newPathNorm + item.Name)
	log.Printf("[DB][MoveItem] folder oldFullPath=%q newFullPath=%q", oldFullPath, newFullPath)

	if err := r.rewriteChildren(item, oldFullPath, newFullPath, func(c *models.File, oldPath string) string {
		return newFullPath + strings.TrimPrefix(c.Path, oldFullPath)
	}); err != nil {
		return err
	}
	item.Path = newPathNorm
	log.Printf("[DB][MoveItem] folder done id=%q path=%q", id, newPathNorm)
	return nil
}

// rewriteChildren общий для RenameItem/MoveItem: проходит по всем детям папки
// (c.Path начинается с oldPrefix) и переписывает им Path через newPathFn.
// Для файлов делает copy+delete в S3.
//
// oldPrefix и newPrefix — нормализованные (с хвостовым "/").
//
// ВАЖНО: если S3 упадёт на середине — часть детей уже переехала, часть нет.
// Это не транзакционно. Для «правильно» нужен outbox/сага.
func (r *Repository) rewriteChildren(
	parent *models.File,
	oldPrefix, newPrefix string,
	newPathFn func(c *models.File, oldPath string) string,
) error {
	for cid, c := range r.DB {
		if cid == parent.ID {
			continue
		}
		if c.Path != oldPrefix && !strings.HasPrefix(c.Path, oldPrefix) {
			continue
		}
		newPath := normalizePath(newPathFn(c, c.Path))
		log.Printf("[DB][rewrite] cid=%q oldPath=%q -> newPath=%q type=%q",
			cid, c.Path, newPath, c.Type)

		if c.Type == "file" {
			oldKey := r.s3Key(c)
			tmp := *c
			tmp.Path = newPath
			newKey := r.s3Key(&tmp)
			if err := r.copyObject(oldKey, newKey); err != nil {
				return err
			}
			if err := r.deleteObject(oldKey); err != nil {
				return err
			}
		}
		r.DB[cid].Path = newPath
	}
	return nil
}

// --- низкоуровневые S3-операции ---

func (r *Repository) deleteObject(key string) error {
	start := time.Now()
	_, err := r.S3.DeleteObject(context.Background(), &s3.DeleteObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
	})
	r.logS3("DeleteObject", key, start, err)
	if err != nil {
		return fmt.Errorf("s3 delete %q: %w", key, err)
	}
	return nil
}

func (r *Repository) copyObject(oldKey, newKey string) error {
	if oldKey == newKey {
		log.Printf("[S3][CopyObject] skip: same key %q", oldKey)
		return nil
	}
	// CopySource: /<bucket>/<url-encoded key> (по сегментам, чтобы сохранить "/").
	src := "/" + r.Bucket + "/" + escapeCopySource(oldKey)
	start := time.Now()
	log.Printf("[S3][CopyObject] start src=%q dst=%q", src, newKey)
	_, err := r.S3.CopyObject(context.Background(), &s3.CopyObjectInput{
		Bucket:     aws.String(r.Bucket),
		CopySource: aws.String(src),
		Key:        aws.String(newKey),
	})
	if err != nil {
		log.Printf("[S3][ERROR] op=CopyObject src=%q dst=%q dur=%s err=%v",
			src, newKey, time.Since(start), err)
		return fmt.Errorf("s3 copy %q -> %q: %w", oldKey, newKey, err)
	}
	log.Printf("[S3][OK] op=CopyObject src=%q dst=%q dur=%s", src, newKey, time.Since(start))
	return nil
}

// escapeCopySource кодирует каждый сегмент ключа, сохраняя "/".
func escapeCopySource(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// --- миграция (опционально) ---

// MigrateKeys переливает объекты из "старых" ключей (Path+Name без нормализации)
// в "новые" (нормализованные). Запускать один раз, если DB персистентна
// и в ней остались записи с Path без хвостового "/".
//
// Если DB в памяти (сбрасывается при рестарте) — не нужна: очистите бакет
// вручную и перезалейте файлы.
func (r *Repository) MigrateKeys() error {
	log.Printf("[migrate] start")
	var moved, skipped, failed int
	for _, item := range r.DB {
		if item.Type != "file" {
			continue
		}
		// Старый ключ — как было в DB (Path мог быть без хвостового "/").
		oldKey := strings.TrimPrefix(item.Path+item.Name, "/")
		// Новый ключ — по нормализованному Path.
		newKey := r.s3KeyFor(item.Path, item.Name)
		if oldKey == newKey {
			skipped++
			continue
		}
		log.Printf("[migrate] id=%q %q -> %q", item.ID, oldKey, newKey)
		if err := r.copyObject(oldKey, newKey); err != nil {
			log.Printf("[migrate][ERROR] id=%q copy: %v", item.ID, err)
			failed++
			continue
		}
		if err := r.deleteObject(oldKey); err != nil {
			log.Printf("[migrate][ERROR] id=%q delete old: %v", item.ID, err)
			failed++
			continue
		}
		moved++
	}
	log.Printf("[migrate] done moved=%d skipped=%d failed=%d", moved, skipped, failed)
	if failed > 0 {
		return fmt.Errorf("migration finished with %d errors", failed)
	}
	return nil
}
