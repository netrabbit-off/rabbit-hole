package middlewares

import (
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"
)

type apiStatusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (w *apiStatusRecorder) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}

	w.status = status
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *apiStatusRecorder) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}

	n, err := w.ResponseWriter.Write(data)
	w.bytes += n

	return n, err
}

func (w *apiStatusRecorder) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}

	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *apiStatusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func ApiRequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		recorder := &apiStatusRecorder{
			ResponseWriter: w,
			status:         http.StatusOK,
		}

		next.ServeHTTP(recorder, r)

		duration := time.Since(start)
		requestID := middleware.GetReqID(r.Context())

		fields := fmt.Sprintf(
			"request_id=%s method=%s path=%s remote=%s status=%d bytes=%d duration=%s",
			requestID,
			r.Method,
			r.URL.Path,
			r.RemoteAddr,
			recorder.status,
			recorder.bytes,
			duration,
		)

		switch {
		case recorder.status >= 500:
			log.Printf("http: ERROR %s", fields)
		case recorder.status >= 400:
			log.Printf("http: WARN %s", fields)
		default:
			log.Printf("http: INFO %s", fields)
		}
	})
}
