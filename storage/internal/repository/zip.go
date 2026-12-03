package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	zipstream "github.com/netrabbit-off/rabbit-hole/internal/zip_stream"
	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

var (
	ErrZipTooLarge = errors.New("folder too large for zip")
	ErrZipFileGone = errors.New("file not found in storage")
)

func (r *Repository) PrepareFolderZip(ctx context.Context, folder *models.File) ([]zipstream.ZipFile, int64, error) {
	const maxFiles = 100000 // ZIP64 по числу записей включится сам

	prefix := r.s3Key(folder) + "/"
	type child struct {
		id   string
		file *models.File
	}
	var children []child
	seenDirs := map[string]bool{}
	for cid, c := range r.DB {
		if cid == folder.ID {
			continue
		}
		key := r.s3Key(c)
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		children = append(children, child{id: cid, file: c})
		if c.Type == "folder" {
			seenDirs[key+"/"] = true
		}
	}
	if len(children) == 0 {
		return []zipstream.ZipFile{}, 0, nil
	}
	if len(children) > maxFiles {
		return nil, 0, fmt.Errorf("%w: %d files > %d", ErrZipTooLarge, len(children), maxFiles)
	}

	folderKeyPrefix := r.s3Key(folder)
	out := make([]zipstream.ZipFile, 0, len(children)+len(seenDirs))
	var total int64

	for dk := range seenDirs {
		rel := strings.TrimPrefix(dk, folderKeyPrefix+"/")
		rel = strings.TrimSuffix(rel, "/")
		out = append(out, zipstream.ZipFile{RelPath: rel, IsDir: true})
	}

	for _, ch := range children {
		if ch.file.Type != "file" {
			continue
		}
		key := r.s3Key(ch.file)
		head, err := r.S3.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(r.Bucket),
			Key:    aws.String(key),
		})
		if err != nil {
			log.Printf("[zip][ERROR] head key=%q: %v", key, err)
			return nil, 0, fmt.Errorf("%w: %s", ErrZipFileGone, ch.file.Name)
		}
		size := int64(0)
		if head.ContentLength != nil {
			size = *head.ContentLength
		}
		total += size
		rel := strings.TrimPrefix(key, folderKeyPrefix+"/")
		out = append(out, zipstream.ZipFile{Key: key, RelPath: rel, Size: size})
	}
	return out, total, nil
}

func (r *Repository) OpenObject(ctx context.Context, key string) (io.ReadCloser, error) {
	out, err := r.S3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(r.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, fmt.Errorf("s3 get %q: %w", key, err)
	}
	return out.Body, nil
}
