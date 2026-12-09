# Live predictions

`corepulse serve --model <artifact.json>` runs one exported neural model on the
dashboard's own resource telemetry and shows each prediction next to the known
label, when there is one. `corepulse predict` replays saved telemetry through the
same code path without a cluster.

Both are read-only. They never change the lab, retrain a model, start a Python
process or contact a model service. Inference is the pure-Go
[`internal/inference`](neural-artifacts.md) package.

## Running it

```bash
# Live, next to the lab (Ubuntu WSL on the maintainer's machine)
go build -o corepulse ./cmd/corepulse
./corepulse serve --model reports/neural-ui/<job>/models/<model>.json

# Offline, no cluster needed
./corepulse predict --model <model>.json \
  --telemetry examples/offline/telemetry.jsonl \
  --runs-dir examples/offline/run-records
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--model` | none | Exported version-1 neural JSON artifact. Without it the panel explains how to enable it. |
| `--window` | `30s` | Trailing feature window. Use the window the model was trained on; the artifact does not record it. |
| `--predictions-log` | `data/predictions.jsonl` | `serve` only. One JSON line per prediction. `data/` is ignored by Git. |
| `--telemetry`, `--runs-dir` | `data/telemetry.jsonl`, `runs` | `predict` only. Saved samples and the run records used as truth. |

The artifact is fully validated at start-up and its exact byte SHA-256 is shown
in the panel and stored with every prediction. An invalid artifact stops `serve`
before the dashboard listens.

## What the model sees

Every 5 seconds the engine checks the telemetry store (sampled every 10 seconds).
When a new sample has arrived it takes the window `(newest − window, newest]` and
computes features with `dataset.ResourceFeatures`, the same function
`corepulse windows` uses for the training CSV. A test builds a window CSV from
the offline example and checks that every resource feature matches the live
computation exactly.

Only the model's retained resource features are passed in: pod counts, CPU,
memory and AMF/UPF missing ratios from `metrics.k8s.io`. Packet probes, protocol
events, labels and timestamps are never inputs. A missing value stays missing
and the model's stored median is used, as in training.

Two differences from training are deliberate and worth knowing:

- Training windows are aligned to the run start; live windows trail the newest
  sample. The same arithmetic, different placement.
- Predictions pause when the newest sample is older than 30 seconds, the same
  freshness rule the resource charts use. Nothing is predicted from stale data.

## Known labels

A prediction gets a known label only when a CorePulse collection owns the lab
for the whole window, read from the shared [ownership marker](collection-ownership.md):

| Owner operation | Label |
| --- | --- |
| `baseline` | `normal` |
| `pod-crash:amf` | `pod_crash:amf` |
| `pod-crash:upf` | `pod_crash:upf` |

An autoencoder sees these as `normal` / `fault`. Everything else stays
**unlabeled** with a reason: no owner, a window that began before the run, an
operation with no scenario (such as offline training), a scenario outside the
model's labels, or an unreadable marker. Unlabeled windows are never counted as
right or wrong.

In replay, labels come from clean run records instead, with the same rule: the
whole window must lie inside one run.

## What the numbers mean

The panel shows the latest prediction, a strip of recent windows (outlined
marks were wrong, faded marks were unlabeled), a table of the last ten, and how
many labeled windows matched. Consecutive windows overlap and share samples, so
that count is a running check, **not** an evaluation score. Use
`corepulse evaluate` and the neural experiment reports for held-out numbers.

MLP scores are softmax outputs and the autoencoder score is reconstruction
error. Neither is a calibrated probability. A model trained on the synthetic
cohort declares `synthetic: true`; the panel and the replay report say so, and
its output shows the pipeline working, not how well it detects lab faults.

## Transport

The panel reads `GET /api/live/stream`, a Server-Sent Events stream that sends
the full status on connect, after every change, and a keep-alive comment every
15 seconds. If the stream fails the page polls `GET /api/live` every 10 seconds.
SSE was chosen over WebSocket because the data only flows one way and it needs
nothing outside the Go standard library. Both endpoints inherit the
loopback-only host guard.

## Joining the log to run records

```bash
./corepulse run-predictions --log data/predictions.jsonl --runs-dir runs \
  --output reports/run-predictions.json
```

`run-predictions` reads the prediction log and groups every window that lies
entirely inside one clean run, using the same half-open rule as `predict`, under
that run's `run_id` and the model hash. Each group has the run's scenario and
interval, the windows themselves, labeled/correct counts and a confusion table.
Windows that cross a run boundary or fall outside every clean run are counted
as unattached. `ownership_disagrees` counts windows whose live owner operation
names a different scenario than the run record; it should be zero.

Run records are evidence and are never rewritten. The join is a separate report
that can be regenerated at any time from the log and the records. A malformed log
line rejects the whole log. As with the live panel, overlapping windows make the
counts a description of what the dashboard showed, not an evaluation.

## Not done yet

- Validation on a real-network trained model. Until a model trained on lab runs
  has been checked here, live accuracy is unmeasured.
- Live telemetry, resource charts and predictions on one shared stream.
