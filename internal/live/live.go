// Package live runs a loaded offline neural artifact against the dashboard's
// rolling resource telemetry. It reads telemetry and the collection-ownership
// marker only; it never changes the lab, retrains, or contacts a model service.
//
// A prediction is not a diagnosis. The model sees Kubernetes resource metrics
// only, its training data is small, and a synthetic artifact says nothing about
// lab performance. Truth labels are shown only when a CorePulse run owns the
// lab for the whole window, so a wrong prediction stays visible instead of
// being explained away.
package live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lazypanic999/CorePulse/internal/collection"
	"github.com/lazypanic999/CorePulse/internal/dataset"
	"github.com/lazypanic999/CorePulse/internal/inference"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// MaxStaleness matches the dashboard's own telemetry freshness rule.
const MaxStaleness = 30 * time.Second

const historyLimit = 60

// Truth names where a known label came from. Unknown is the honest default.
type Truth struct {
	Label     string     `json:"label,omitempty"`
	Source    string     `json:"source"`
	Operation string     `json:"operation,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	StartedAt *time.Time `json:"run_started_at,omitempty"`
}

type Prediction struct {
	WindowStart time.Time           `json:"window_start"`
	WindowEnd   time.Time           `json:"window_end"`
	PredictedAt time.Time           `json:"predicted_at"`
	SampleCount int                 `json:"sample_count"`
	Features    map[string]*float64 `json:"features"`
	Result      inference.Result    `json:"result"`
	Truth       Truth               `json:"truth"`
	// Correct is nil when no truth label applies to this window.
	Correct *bool  `json:"correct,omitempty"`
	ModelID string `json:"model_sha256"`
}

type ModelInfo struct {
	Kind          string   `json:"kind"`
	Task          string   `json:"task"`
	Synthetic     bool     `json:"synthetic"`
	Labels        []string `json:"labels"`
	FeatureNames  []string `json:"feature_names"`
	SHA256        string   `json:"sha256"`
	File          string   `json:"file"`
	WindowSeconds float64  `json:"window_seconds"`
}

type Summary struct {
	Predictions int            `json:"predictions"`
	Labeled     int            `json:"labeled"`
	Correct     int            `json:"correct"`
	Confusion   map[string]int `json:"confusion"` // "truth→predicted" counts over the in-memory history.
}

type Status struct {
	Available bool         `json:"available"`
	State     string       `json:"state"`
	Message   string       `json:"message"`
	Model     *ModelInfo   `json:"model,omitempty"`
	Latest    *Prediction  `json:"latest,omitempty"`
	History   []Prediction `json:"history"`
	Summary   Summary      `json:"summary"`
	LogFile   string       `json:"log_file,omitempty"`
}

type Options struct {
	Window time.Duration
	// LogPath receives one JSON line per prediction. Empty disables the log.
	LogPath string
	// Ownership is replaceable for tests; nil uses collection.InspectOwnership.
	Ownership func() collection.OwnershipState
	Now       func() time.Time
}

type Engine struct {
	model   *inference.Model
	info    ModelInfo
	options Options

	// Serialize complete steps, including the deduplication check and log write.
	// mu remains separate so snapshots/subscribers do not wait for file I/O.
	stepMu      sync.Mutex
	mu          sync.Mutex
	history     []Prediction
	lastWindow  time.Time
	state       string
	message     string
	subscribers map[chan struct{}]struct{}
	// truthFor overrides ownership-based truth (replay uses run records).
	truthFor func(windowStart time.Time) Truth
}

// LoadModel reads a bounded artifact file and records its exact byte hash.
func LoadModel(path string) (*inference.Model, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, inference.MaxArtifactBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > inference.MaxArtifactBytes {
		return nil, "", fmt.Errorf("model artifact exceeds %d bytes", inference.MaxArtifactBytes)
	}
	model, err := inference.Load(strings.NewReader(string(data)))
	if err != nil {
		return nil, "", fmt.Errorf("model artifact %s: %w", filepath.Base(path), err)
	}
	sum := sha256.Sum256(data)
	return model, hex.EncodeToString(sum[:]), nil
}

func NewEngine(model *inference.Model, sha, file string, options Options) (*Engine, error) {
	if model == nil {
		return nil, fmt.Errorf("live prediction needs a loaded model")
	}
	if options.Window < time.Second || options.Window > time.Hour {
		return nil, fmt.Errorf("live window must be between 1s and 1h")
	}
	if options.Ownership == nil {
		options.Ownership = collection.InspectOwnership
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	meta := model.Metadata()
	return &Engine{
		model: model, options: options,
		info:  ModelInfo{Kind: meta.Kind, Task: meta.Task, Synthetic: meta.Synthetic, Labels: meta.Labels, FeatureNames: meta.FeatureNames, SHA256: sha, File: filepath.Base(file), WindowSeconds: options.Window.Seconds()},
		state: "waiting", message: "Waiting for resource telemetry.", subscribers: map[chan struct{}]struct{}{},
	}, nil
}

// Step predicts once for the trailing window that ends at the newest sample.
// It returns nil when there is nothing new to predict.
func (e *Engine) Step(samples []telemetry.Sample) (*Prediction, error) {
	e.stepMu.Lock()
	defer e.stepMu.Unlock()

	if len(samples) == 0 {
		e.setState("waiting", "Waiting for resource telemetry.")
		return nil, nil
	}
	end := samples[0].Timestamp
	for _, sample := range samples {
		if sample.Timestamp.After(end) {
			end = sample.Timestamp
		}
	}
	now := e.options.Now()
	if now.Sub(end) > MaxStaleness {
		e.setState("stale", fmt.Sprintf("Newest telemetry is from %s; predictions pause until fresh samples arrive.", end.UTC().Format(time.RFC3339)))
		return nil, nil
	}
	e.mu.Lock()
	seen := !e.lastWindow.IsZero() && !end.After(e.lastWindow)
	e.mu.Unlock()
	if seen {
		return nil, nil
	}
	// Trailing window (end-window, end]: the newest sample always belongs to it.
	start := end.Add(-e.options.Window)
	window := []telemetry.Sample{}
	for _, sample := range samples {
		if sample.Timestamp.After(start) && !sample.Timestamp.After(end) {
			window = append(window, sample)
		}
	}
	all, err := dataset.ResourceFeatures(window)
	if err != nil {
		e.setState("error", err.Error())
		return nil, err
	}
	inputs := map[string]*float64{}
	for _, name := range e.info.FeatureNames {
		value, ok := all[name]
		if !ok {
			err := fmt.Errorf("model feature %s is not a live resource feature", name)
			e.setState("error", err.Error())
			return nil, err
		}
		inputs[name] = value
	}
	result, err := e.model.Predict(inputs)
	if err != nil {
		e.setState("error", err.Error())
		return nil, err
	}
	prediction := Prediction{WindowStart: start, WindowEnd: end, PredictedAt: now.UTC(), SampleCount: len(window), Features: inputs, Result: result, ModelID: e.info.SHA256}
	if e.truthFor != nil {
		prediction.Truth = e.truthFor(start)
	} else {
		prediction.Truth = e.truth(start)
	}
	if prediction.Truth.Label != "" {
		correct := prediction.Truth.Label == result.Predicted
		prediction.Correct = &correct
	}
	if err := e.appendLog(prediction); err != nil {
		e.setState("error", "Prediction log: "+err.Error())
		return &prediction, err
	}
	e.mu.Lock()
	e.lastWindow = end
	e.history = append(e.history, clonePrediction(prediction))
	if len(e.history) > historyLimit {
		e.history = e.history[len(e.history)-historyLimit:]
	}
	e.state, e.message = "live", ""
	e.notifyLocked()
	e.mu.Unlock()
	return &prediction, nil
}

// truth maps the cooperative ownership marker to a label in the model's own
// label space. Windows that began before the owning run started, or any lab
// state without a CorePulse owner, stay unlabeled.
func (e *Engine) truth(windowStart time.Time) Truth {
	state := e.options.Ownership()
	if !state.Available || state.InspectionRequired {
		return Truth{Source: "ownership marker unreadable"}
	}
	if !state.Locked || state.Owner == nil {
		return Truth{Source: "no CorePulse run owns the lab"}
	}
	owner := state.Owner
	started := owner.StartedAt
	truth := Truth{Operation: owner.Operation, StartedAt: &started}
	scenario := ""
	switch owner.Operation {
	case "baseline":
		scenario = "normal"
	case "pod-crash:amf", "pod-crash:upf":
		scenario = "pod_crash:" + strings.TrimPrefix(owner.Operation, "pod-crash:")
	default:
		truth.Source = "owner operation has no scenario label"
		return truth
	}
	if windowStart.Before(started) {
		truth.Source = "window began before the run"
		return truth
	}
	label := MapScenario(scenario, e.info.Labels)
	if label == "" {
		truth.Source = "scenario is outside the model's labels"
		return truth
	}
	truth.Label, truth.Source = label, "collection ownership"
	return truth
}

// MapScenario converts a window-CSV scenario into a model label: autoencoders
// use normal/fault, classifiers their own scenario names.
func MapScenario(scenario string, labels []string) string {
	if len(labels) == 2 && labels[0] == "normal" && labels[1] == "fault" {
		if scenario == "normal" {
			return "normal"
		}
		return "fault"
	}
	for _, label := range labels {
		if label == scenario {
			return label
		}
	}
	return ""
}

func (e *Engine) appendLog(prediction Prediction) error {
	if e.options.LogPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(e.options.LogPath), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(e.options.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	data, err := json.Marshal(prediction)
	if err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (e *Engine) setState(state, message string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == state && e.message == message {
		return
	}
	e.state, e.message = state, message
	e.notifyLocked()
}

func (e *Engine) notifyLocked() {
	for ch := range e.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Subscribe returns a channel that receives a signal after every state change.
func (e *Engine) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	e.mu.Lock()
	e.subscribers[ch] = struct{}{}
	e.mu.Unlock()
	return ch, func() {
		e.mu.Lock()
		delete(e.subscribers, ch)
		e.mu.Unlock()
	}
}

func (e *Engine) Snapshot(limit int) Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	info := e.info
	info.Labels = append([]string(nil), info.Labels...)
	info.FeatureNames = append([]string(nil), info.FeatureNames...)
	status := Status{Available: true, State: e.state, Message: e.message, Model: &info, History: []Prediction{}, Summary: Summary{Confusion: map[string]int{}}, LogFile: filepath.Base(e.options.LogPath)}
	if e.options.LogPath == "" {
		status.LogFile = ""
	}
	for _, p := range e.history {
		status.Summary.Predictions++
		if p.Correct != nil {
			status.Summary.Labeled++
			if *p.Correct {
				status.Summary.Correct++
			}
			status.Summary.Confusion[p.Truth.Label+"→"+p.Result.Predicted]++
		}
	}
	if n := len(e.history); n > 0 {
		latest := clonePrediction(e.history[n-1])
		status.Latest = &latest
		if limit <= 0 || limit > n {
			limit = n
		}
		for _, prediction := range e.history[n-limit:] {
			status.History = append(status.History, clonePrediction(prediction))
		}
	}
	return status
}

// Start predicts after each telemetry capture interval until ctx ends.
func (e *Engine) Start(ctx context.Context, store *telemetry.Store, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			samples, _ := store.Snapshot()
			_, _ = e.Step(samples)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
