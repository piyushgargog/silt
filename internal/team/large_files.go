package team

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/piyushgargog/silt/internal/asset"
)

func (s Server) largeFile(w http.ResponseWriter, r *http.Request, id, hash, role string) {
	if s.AssetDir == "" {
		http.NotFound(w, r)
		return
	}
	if !asset.Valid(hash) {
		http.Error(w, "invalid object name", 400)
		return
	}
	if role == "viewer" && r.Method == http.MethodPut {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// Limit active disk streams per server handler, including long downloads.
	select {
	case s.assetSlots <- struct{}{}:
		defer func() { <-s.assetSlots }()
	default:
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	dir := filepath.Join(s.AssetDir, id)
	switch r.Method {
	case http.MethodPut:
		if r.ContentLength > asset.Limit {
			w.WriteHeader(413)
			return
		}
		controller := http.NewResponseController(w)
		deadline := time.Now().Add(15 * time.Minute)
		_ = controller.SetReadDeadline(deadline)
		_ = controller.SetWriteDeadline(deadline)
		_, _, e := asset.Store(dir, hash, r.Body)
		if errors.Is(e, asset.ErrInvalid) {
			w.WriteHeader(422)
			return
		}
		if e != nil {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(204)
	case http.MethodGet, http.MethodHead:
		f, e := os.Open(filepath.Join(dir, hash))
		if os.IsNotExist(e) {
			http.NotFound(w, r)
			return
		}
		if e != nil {
			w.WriteHeader(500)
			return
		}
		defer f.Close()
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Minute))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, hash, time.Time{}, f)
	default:
		w.WriteHeader(405)
	}
}
