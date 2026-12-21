package utils

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
)

func DecodeJSON(w http.ResponseWriter, r *http.Request, destination any, maxJSONBodySize int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodySize)

	decoder := json.NewDecoder(r.Body)

	if err := decoder.Decode(destination); err != nil {
		return err
	}

	var extra any

	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}

	return nil
}

func WriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("http: JSON encode error: %v", err)
	}
}

func PlaylistNotFound(w http.ResponseWriter) {
	http.Error(w, "playlist not found", http.StatusNotFound)
}
