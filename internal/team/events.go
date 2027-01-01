package team

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type changeEntry struct {
	Rev     int64  `json:"rev"`
	Actor   string `json:"actor"`
	Created string `json:"created"`
}

type broker struct {
	mu   sync.Mutex
	subs map[string]map[chan int64]struct{}
}

func newBroker() *broker {
	return &broker{subs: make(map[string]map[chan int64]struct{})}
}

func (b *broker) subscribe(project string) (chan int64, func()) {
	ch := make(chan int64, 16)
	b.mu.Lock()
	if b.subs[project] == nil {
		b.subs[project] = make(map[chan int64]struct{})
	}
	b.subs[project][ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if set := b.subs[project]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(b.subs, project)
			}
		}
		b.mu.Unlock()
	}
}

func (b *broker) publish(project string, rev int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[project] {
		select {
		case ch <- rev:
		default:
			// Slow subscriber will catch up via GET /changes.
		}
	}
}

func (s Server) changes(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			http.Error(w, "invalid cursor", 400)
			return
		}
		after = v
	}
	rows, err := s.DB.QueryContext(r.Context(), "SELECT rev,actor,created FROM revisions WHERE project=$1 AND rev>$2 ORDER BY rev ASC LIMIT 200", id, after)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	defer rows.Close()
	list := []changeEntry{}
	latest := after
	for rows.Next() {
		var e changeEntry
		if err = rows.Scan(&e.Rev, &e.Actor, &e.Created); err != nil {
			http.Error(w, "storage error", 500)
			return
		}
		list = append(list, e)
		latest = e.Rev
	}
	if err = rows.Err(); err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"project": id,
		"latest":  latest,
		"changes": list,
	})
}

func (s Server) events(w http.ResponseWriter, r *http.Request, id string, hub *broker) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	var after int64
	rawCursor := r.Header.Get("Last-Event-ID")
	if rawCursor == "" {
		rawCursor = r.URL.Query().Get("after")
	}
	if rawCursor != "" {
		v, err := strconv.ParseInt(rawCursor, 10, 64)
		if err != nil || v < 0 {
			http.Error(w, "invalid cursor", 400)
			return
		}
		after = v
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := hub.subscribe(id)
	defer unsub()

	sendRev := func(rev int64) {
		payload, _ := json.Marshal(map[string]any{"project": id, "rev": rev})
		fmt.Fprintf(w, "id: %d\nevent: revision\ndata: %s\n\n", rev, payload)
		flusher.Flush()
	}

	// Emit missed revisions after subscribing so no update slips between query and watch.
	rows, err := s.DB.QueryContext(r.Context(), "SELECT rev FROM revisions WHERE project=$1 AND rev>$2 ORDER BY rev ASC LIMIT 200", id, after)
	if err != nil {
		http.Error(w, "storage error", 500)
		return
	}
	lastSent := after
	for rows.Next() {
		var rev int64
		if rows.Scan(&rev) == nil && rev > lastSent {
			sendRev(rev)
			lastSent = rev
		}
	}
	rows.Close()
	if lastSent == after {
		fmt.Fprint(w, ": connected\n\n")
		flusher.Flush()
	}

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case rev := <-ch:
			if rev > lastSent {
				sendRev(rev)
				lastSent = rev
			}
		case <-ticker.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}
