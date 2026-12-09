package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/lazypanic999/CorePulse/internal/live"
)

const liveHistory = 30

func liveDisabled() live.Status {
	return live.Status{Available: false, State: "disabled", Message: "Start the dashboard with --model pointing to an exported neural JSON artifact to see live predictions.", History: []live.Prediction{}, Summary: live.Summary{Confusion: map[string]int{}}}
}

func (s *Server) liveStatus() live.Status {
	if s.Live == nil {
		return liveDisabled()
	}
	return s.Live.Snapshot(liveHistory)
}

func (s *Server) livePredictions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.liveStatus())
}

// liveStream sends the prediction status as Server-Sent Events: once on
// connect, after every engine change, and as a keep-alive comment. It is
// read-only and inherits the loopback-only host guard.
func (s *Server) liveStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Streaming is not supported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func() bool {
		data, err := json.Marshal(s.liveStatus())
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: status\ndata: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	// Subscribe before the first send so a change between the initial
	// snapshot and the subscription is not lost.
	var updates <-chan struct{}
	if s.Live != nil {
		ch, cancel := s.Live.Subscribe()
		defer cancel()
		updates = ch
	}
	if !send() {
		return
	}
	keepAlive := time.NewTicker(s.streamKeepAlive())
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-updates:
			if !send() {
				return
			}
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) streamKeepAlive() time.Duration {
	if s.keepAlive > 0 {
		return s.keepAlive
	}
	return 15 * time.Second
}
