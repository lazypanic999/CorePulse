package dashboard

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lazypanic999/CorePulse/internal/collection"
	"github.com/lazypanic999/CorePulse/internal/corepulse"
	"github.com/lazypanic999/CorePulse/internal/live"
	"github.com/lazypanic999/CorePulse/internal/neural"
	"github.com/lazypanic999/CorePulse/internal/runrecord"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

//go:embed web/*
var webFiles embed.FS

type Server struct {
	SessionID      string
	Client         corepulse.Client
	RunsDir        string
	Telemetry      *telemetry.Store
	EvaluationPath string
	Neural         *neural.Manager
	Live           *live.Engine
	keepAlive      time.Duration

	// The protocol view reads four pod logs; several tabs polling every
	// 30 s share one read per protocolCacheTTL.
	protocolMu      sync.Mutex
	protocolAt      time.Time
	protocolPayload map[string]any
}

const protocolCacheTTL = 25 * time.Second

func New(client corepulse.Client, runsDir string) http.Handler {
	return NewWithTelemetry(client, runsDir, nil)
}

func NewWithTelemetry(client corepulse.Client, runsDir string, store *telemetry.Store) http.Handler {
	return NewWithEvaluation(client, runsDir, store, filepath.Join("reports", "evaluation.json"))
}

func NewWithEvaluation(client corepulse.Client, runsDir string, store *telemetry.Store, evaluationPath string) http.Handler {
	return NewWithSession(client, runsDir, store, evaluationPath, "")
}

func NewWithSession(client corepulse.Client, runsDir string, store *telemetry.Store, evaluationPath, sessionID string) http.Handler {
	return NewWithNeural(client, runsDir, store, evaluationPath, sessionID, nil)
}

func NewWithNeural(client corepulse.Client, runsDir string, store *telemetry.Store, evaluationPath, sessionID string, manager *neural.Manager) http.Handler {
	return NewWithLive(client, runsDir, store, evaluationPath, sessionID, manager, nil)
}

// NewWithLive adds an optional live prediction engine. A nil engine keeps the
// prediction panel in its explained, disabled state.
func NewWithLive(client corepulse.Client, runsDir string, store *telemetry.Store, evaluationPath, sessionID string, manager *neural.Manager, engine *live.Engine) http.Handler {
	return (&Server{Client: client, RunsDir: runsDir, Telemetry: store, EvaluationPath: evaluationPath, SessionID: sessionID, Neural: manager, Live: engine}).Handler()
}

// Handler builds the routes for a configured Server.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/overview", s.overview)
	mux.HandleFunc("GET /api/plan", s.plan)
	mux.HandleFunc("GET /api/runs", s.runs)
	mux.HandleFunc("GET /api/telemetry", s.telemetry)
	mux.HandleFunc("GET /api/service-check", s.serviceCheck)
	mux.HandleFunc("GET /api/protocol", s.protocol)
	mux.HandleFunc("GET /api/evaluation", s.evaluation)
	mux.HandleFunc("GET /api/neural", s.neuralStatus)
	mux.HandleFunc("POST /api/neural/start", s.neuralStart)
	mux.HandleFunc("POST /api/neural/predict", s.neuralPredict)
	mux.HandleFunc("GET /api/live", s.livePredictions)
	mux.HandleFunc("GET /api/live/stream", s.liveStream)
	mux.HandleFunc("GET /api/collection", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			collection.OwnershipState
			SessionID string `json:"session_id,omitempty"`
		}{collection.InspectOwnership(), s.SessionID})
	})
	mux.HandleFunc("POST /api/experiments/pod-crash", s.runPodCrash)
	web, _ := fs.Sub(webFiles, "web")
	mux.Handle("/", http.FileServer(http.FS(web)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Dashboard accepts loopback hosts only"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) telemetry(w http.ResponseWriter, _ *http.Request) {
	if s.Telemetry == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "samples": []any{}, "message": "Telemetry collector is not running"})
		return
	}
	samples, lastError := s.Telemetry.Snapshot()
	if len(samples) > 60 {
		samples = samples[len(samples)-60:]
	}
	available := len(samples) > 0 && time.Since(samples[len(samples)-1].Timestamp) < 30*time.Second && lastError == ""
	result := map[string]any{"available": available, "source": telemetry.Source, "samples": samples, "message": lastError}
	if len(samples) > 0 {
		result["latest"] = samples[len(samples)-1]
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) serviceCheck(w http.ResponseWriter, _ *http.Request) {
	probe, err := corepulse.ProbeService(s.Client)
	if err != nil {
		probe.Detail = err.Error()
	}
	writeJSON(w, http.StatusOK, probe)
}

// protocol reports N2 and N4 link states from recent UE, gNB, SMF and UPF
// logs. It only reads; "unknown" means not observed.
func (s *Server) protocol(w http.ResponseWriter, _ *http.Request) {
	s.protocolMu.Lock()
	defer s.protocolMu.Unlock()
	if s.protocolPayload != nil && time.Since(s.protocolAt) < protocolCacheTTL {
		writeJSON(w, http.StatusOK, s.protocolPayload)
		return
	}
	s.protocolPayload, s.protocolAt = s.readProtocol(), time.Now()
	writeJSON(w, http.StatusOK, s.protocolPayload)
}

func (s *Server) readProtocol() map[string]any {
	checkedAt := time.Now().UTC().Format(time.RFC3339)
	components, err := corepulse.CollectProtocolEvents(s.Client)
	if err != nil {
		return map[string]any{
			"available": false, "detail": err.Error(), "checked_at": checkedAt,
			"links": corepulse.LinkStatus{N2: corepulse.LinkUnknown, N4: corepulse.LinkUnknown},
		}
	}
	return map[string]any{
		"available": true, "checked_at": checkedAt,
		"links":              corepulse.Links(components),
		"pfcp_peer_mismatch": corepulse.DetectPFCPPeerMismatch(components),
	}
}

func loopbackHost(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	report, err := corepulse.Discover(s.Client)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"connected":  false,
			"mode":       "preview",
			"message":    "Kubernetes lab is unavailable. Reference topology is shown; no live metrics or predictions are displayed.",
			"detail":     err.Error(),
			"checked_at": time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connected": true, "mode": "live", "report": report,
		"checked_at": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) plan(w http.ResponseWriter, r *http.Request) {
	plan, err := corepulse.PlanPodCrash(r.URL.Query().Get("target"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) runs(w http.ResponseWriter, _ *http.Request) {
	entries, err := os.ReadDir(s.RunsDir)
	if os.IsNotExist(err) {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []any{}})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not read run records"})
		return
	}
	type record struct {
		data    map[string]any
		started string
	}
	records := []record{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := runrecord.Read(filepath.Join(s.RunsDir, entry.Name()))
		if err != nil {
			continue
		}
		var value map[string]any
		if json.Unmarshal(data, &value) == nil && value["run_id"] != nil {
			started, _ := value["started_at"].(string)
			records = append(records, record{data: value, started: started})
		}
	}
	// A local lab typically has few records; cap the response for the UI.
	for i := 0; i < len(records); i++ {
		for j := i + 1; j < len(records); j++ {
			if records[j].started > records[i].started {
				records[i], records[j] = records[j], records[i]
			}
		}
	}
	result := []map[string]any{}
	for i, record := range records {
		if i >= 20 {
			break
		}
		result = append(result, record.data)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": result})
}

// localJSONRequest is the shared guard for state-changing endpoints: a JSON
// body (parameters such as charset allowed) and no cross-origin browser caller.
func localJSONRequest(r *http.Request) (int, error) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return http.StatusUnsupportedMediaType, errors.New("JSON request required")
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
		return http.StatusForbidden, errors.New("Cross-origin request denied")
	}
	return 0, nil
}

func (s *Server) runPodCrash(w http.ResponseWriter, r *http.Request) {
	if status, err := localJSONRequest(r); err != nil {
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	var request struct {
		Target  string `json:"target"`
		Confirm string `json:"confirm"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request"})
		return
	}
	if request.Confirm != "DELETE_ONE_LAB_POD" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Explicit confirmation is required"})
		return
	}
	if _, err := corepulse.PlanPodCrash(request.Target); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var result map[string]any
	_, err := collection.WithOwnership("pod-crash:"+request.Target, func() (int, error) {
		var collectErr error
		result, collectErr = s.collectPodCrash(request.Target)
		return 0, collectErr
	})
	if err != nil {
		status := http.StatusConflict
		if result != nil {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	status := http.StatusOK
	if result["status"] != "recovered" || result["service_recovery"].(collection.Recovery).Status != "service_recovered" || collection.ControlPlaneLost(result) {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}
