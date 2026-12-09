# Changelog

## Unreleased

- Serialize concurrent live prediction updates so a telemetry window is logged and published once. Return independent prediction and snapshot values so callers cannot change stored features, model metadata, predictions or correctness counts.

- Add `corepulse run-predictions`, which joins the live prediction log to clean run records. Windows that lie entirely inside one run are grouped by `run_id` and model hash with labeled/correct counts, a confusion table and the windows themselves; boundary-crossing and out-of-run windows are counted as unattached, and windows whose live owner operation contradicts the run record are counted. Run records are not modified and a malformed log line rejects the whole log.

- Fix a race in the live prediction stream: the dashboard subscribed to engine updates only after sending the first snapshot, so a prediction made in between could be missed until the next one.

- Add live predictions. `corepulse serve --model <artifact.json>` runs an exported neural artifact in pure Go on the trailing 30-second window of resource telemetry and streams each prediction to a new Live prediction panel over Server-Sent Events (`/api/live/stream`, with `/api/live` as a polling fallback). Features come from the new `dataset.ResourceFeatures`, which `corepulse windows` now also uses, and a test checks that live and CSV features match exactly. A known label appears only while a `baseline` or `pod-crash` collection owns the lab for the whole window; other windows stay unlabeled and are never scored, and wrong predictions stay visible. Predictions pause on stale telemetry and are appended to `data/predictions.jsonl` with inputs and the artifact hash. `corepulse predict` replays saved telemetry against run records through the same path. Read-only: nothing here changes the lab.

- Add a read-only `source-frames` CLI diagnostic for Metrics API source metadata in raw telemetry. Per pod name it reports known and unknown captures, unique versus repeated source frames, equal-value and conflicting frames, capture-to-source age, future and regressing source timestamps, windows and name reappearances. Legacy rows stay unknown, malformed input is rejected whole, and an earlier report survives a failed run. Labels, CSVs and splits are unchanged.

- Resolve the exact Pod -> ReplicaSet -> Deployment controller chain by UID before a pod-crash deletion. A shared name prefix, matching labels, a missing or duplicated controller flag, a stale owner UID, or a ReplicaSet in another namespace refuses before any delete. The delete is sent as `kubectl delete --raw` with a DeleteOptions UID precondition, and recovery requires a replacement with a new UID under the same Deployment UID. Run records add `pod_deleted_uid`, `replica_set`, `replica_set_uid`, `deployment_uid` and `replacement_pod_uid`. Read-only checks keep their existing selection.

- Coordinate the mutating lab helpers with shared collection ownership. `recover-service.sh`, `repair-populate.sh`, `configure-gnb-n3.sh` and `configure-pfcp.py` re-execute under the new `corepulse hold`, which takes the same marker as CLI and dashboard collection, refuses on contention before any cluster call, forwards interrupts to the helper and releases only after it has exited. Helpers confirm their token with `corepulse ownership-check`. They now need a CorePulse binary and refuse without one; a killed `hold` leaves the marker for the existing conservative recovery.

## v0.2.4 — 2026-11-09 (preview)

- Generate an SBOM attestation with the published container and exclude local Claude workspace metadata from Docker build contexts.

- Include the native executable's Go runtime/standard-library license notice alongside the project MIT license in archives and the image. Archive execution checks require the notice file; separately bundled Kubernetes/base-image components remain under their upstream licenses.

- Update the container's bundled kubectl from v1.35.1 to the current v1.35.10 patch in the same minor line. Build the image in ordinary Linux CI and execute CorePulse version plus kubectl client-version checks with networking disabled and a read-only root filesystem. Native CorePulse code and evaluation semantics are unchanged.

## v0.2.3 — 2026-11-09 (preview)

- Gate release/container publication on executing the actual Linux amd64, Windows amd64 and macOS arm64 archives, checking packaged versions and both synthetic holdout modes. Linux arm64 and Darwin amd64 remain cross-built without native execution checks.

- Add a read-only `doctor` CLI report with distinct ownership, context, workload, packet, N2/N4, metric-coverage and stable-pod checks. It never starts a run or repairs the lab; incomplete prerequisites exit 2 and active collection blocks further cluster inspection.

- Run native Windows/macOS offline regression checks alongside the Linux minimum-version job. Build release archives and the container with the maintained toolchain pinned in `.go-version`; older Go 1.22 Mach-O binaries can fail to launch on current macOS due to missing UUID load commands. New Go 1.27 macOS archives require macOS 13 or later.

- Record explicit prospective session declarations in baseline/fault/dashboard checkpoints and optional window metadata. Add deterministic, hash-bound whole-session holdouts with schema-2 evaluation, complete-session embargo purging, refusal of unknown/insufficient groups and explicit dashboard grouping. Legacy run-mode data remains compatible; declarations do not certify independence.

## v0.2.2 — 2026-11-09 (preview)

- Treat ping failures without valid positive transmitted-packet counts as unavailable, not observed packet loss. Preserve unknown/legacy 0/0 counters as empty CSV/window features while retaining genuine zero replies; unobserved final probes cannot qualify a fault as clean.

- Show shared collection ownership in the dashboard and disable run/typed-confirmation controls while locked, unavailable or submitting. Add a read-only ownership endpoint without release tokens or paths; reject relative lock overrides that could resolve differently across working trees.

## v0.2.1 — 2026-11-09 (preview)

- Distinguish live capture times from Metrics API source intervals in the resource panel. Show per-pod metadata coverage and averaging windows; historical unknown intervals remain explicit instead of implying fresh measurements.

- Add a deterministic, explicitly synthetic no-cluster walkthrough through windows, splitting and evaluation. A synthetic report marker/warning keeps invented tutorial scores separate from lab measurements; CI checks the complete example pipeline.

- Recompute saved evaluation scores from retained predictions before dashboard display. Reject mismatched confusion matrices, support, run votes, window identities, split roles or omitted comparisons without fitting models or reading the raw dataset.

- Use consistent half-open run intervals in sample and window exports: a capture at adjacent runs' shared boundary belongs only to the next run, and a capture at the final end remains excluded.

- Serialize CLI baseline batches and applied CLI/dashboard faults with shared, inspectable collection ownership before preflight. Forced termination retains ownership for conservative manual recovery; cross-user/WSL callers must configure a common marker directory.

- Preserve optional per-pod Metrics API source timestamps and averaging windows in new telemetry. Reject malformed metadata while retaining unknown legacy intervals; capture-time labels, resource values and fitted features remain unchanged.

## v0.2.0 — 2026-11-09 (preview)

- Service-aware experiment guards: observed N2/PFCP starting conditions, six-workload checks, and explicit lab context selection in Go and the lab helpers.
- Durable run checkpoints before mutation and through recovery; cancellable baselines preserve excluded interrupted evidence. Optional pre-run metrics warmup handles replacement-pod metric lag without relabelling failed intervals.
- Timestamped UE/gNB/SMF/UPF observations, stale PFCP peer detection, and N2 recovery outcomes separate from packet delivery.
- Curated sample CSV with explicit missing-vs-zero fields and protocol/probe evidence. Run-aligned feature windows, source-hash-bound whole-run splits and optional capture-time embargoes prepare offline studies.
- Resource-only nearest-centroid and normal-deviation references with training-only preprocessing, majority/probe comparisons, full held-out predictions, confusion matrices, F1 and abstention coverage.
- Read-only offline evaluation dashboard, distinct from live service checks, with updated real captures and an expandable mistakes table.
- Local reference cohort: 12 verified baselines, five AMF and five UPF faults. Of 60 feature windows, 31 trained the references, 20 were held out and nine were purged. The scenario classifier misses AMF and the binary resource method trails the packet rule; these are exploratory single-session results with explicit metric-timing limits.
- Code of Conduct, private vulnerability reporting, contributor guidance, scoped help issues and offline Go/Bash/Python fixture checks.

The public dataset card and aggregate report describe the evidence and limitations. Raw inputs remain local. This preview does not serve live model predictions and does not claim production readiness or certified measurement-time independence.

## v0.1.0 — 2026-10-31 (preview)

- Go CLI for lab discovery, a guarded AMF/UPF pod crash, and labeled CSV generation.
- Local dashboard with observed topology, live Kubernetes pod CPU/memory charts, and run history.
- Reproducible UERANSIM gNB N3 address correction for the tested Minikube lab.
- First end-to-end lab verification and a recorded AMF recovery experiment.

This preview does not include Open5GS protocol metrics, a trained detection model, or predictions. The first captured dataset includes lab startup and diagnostic activity and is not a clean model training set.
