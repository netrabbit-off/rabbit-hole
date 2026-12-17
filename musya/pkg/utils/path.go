package utils

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var MusicDir = filepath.Join(os.Getenv("HOME"), "disk", "Music")

// ------------------------------------------------------------
// PATH SECURITY
// ------------------------------------------------------------

func AudioPath(filename string) (string, error) {
	if filename == "" {
		return "", errors.New("empty filename")
	}

	if filepath.IsAbs(filename) {
		return "", errors.New("absolute paths are not allowed")
	}

	root, err := filepath.Abs(MusicDir)
	if err != nil {
		return "", fmt.Errorf("resolve music directory: %w", err)
	}

	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve music directory symlinks: %w", err)
	}

	cleaned := filepath.Clean(filename)

	if cleaned == "." || cleaned == ".." ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid file path")
	}

	path := filepath.Join(root, cleaned)

	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve audio path: %w", err)
	}

	rel, err := filepath.Rel(root, absolutePath)
	if err != nil {
		return "", fmt.Errorf("check audio path: %w", err)
	}

	if rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes music directory")
	}

	resolvedPath, err := filepath.EvalSymlinks(absolutePath)
	if err != nil {
		return "", fmt.Errorf("resolve audio file: %w", err)
	}

	resolvedRel, err := filepath.Rel(root, resolvedPath)
	if err != nil {
		return "", fmt.Errorf("check resolved audio path: %w", err)
	}

	if resolvedRel == ".." ||
		strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) {
		return "", errors.New("symlink escapes music directory")
	}

	return resolvedPath, nil
}
