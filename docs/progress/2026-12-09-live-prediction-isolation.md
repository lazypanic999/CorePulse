# Live prediction isolation, 9 December 2026

Branch: `codex/live-prediction-isolation`.

## Changes

Two regression tests reproduced failures in the existing, uncommitted live
prediction implementation before the fix:

- Concurrent `Step` calls could publish the same telemetry window twice. A
  32-caller test observed two predictions for a single timestamp.
- A caller could change a returned prediction's feature values, outputs, scores,
  correctness or run start time and thereby change the engine's stored history
  and summary. Snapshot model lists and history shared mutable storage too.

`Step` now serializes the timestamp check, inference, log write and history update
with a separate mutex. Snapshot readers retain their existing mutex and do not
wait for the prediction log's file I/O. History stores an independent prediction;
snapshots copy all nested mutable values, including model feature/label lists.
The latest prediction and history entries in a snapshot are independent as well.

Implementation files changed in this session: `internal/live/live.go`,
`internal/live/copy.go`, `internal/live/isolation_test.go`.

## Validation

All checks used fixtures, hand-authored arithmetic models or synthetic data.
No cluster, collector or fault experiment was started.

- `gofmt -w cmd internal`, `go test ./...`, `go vet ./...`: passed.
- `python3 -m unittest discover -s scripts/tests -p 'test_*.py'`: 16 passed
  in WSL with native Linux Go on PATH. The first helper invocation skipped the
  context-pinning class because Go was missing from its PATH; the complete suite
  was rerun with Go available, using fake Kubernetes commands only.
- `ruff check ml`: passed.
- `pytest ml`: 179 passed, including Go-versus-PyTorch parity.
- `go test -race ./internal/live -count=3`: passed on Linux Go 1.27.3.
- The two new regression tests passed with `-count=30` on Windows Go 1.27.3.
- `git diff --check`: passed.

To repeat the focused checks:

```bash
go test ./internal/live -run 'TestPredictionAndSnapshotsCannotMutateEngineHistory|TestConcurrentStepsPublishEachWindowOnce' -count=30
go test -race ./internal/live -count=3
```

## Scope and publication

The checkout already contained substantial tracked and untracked live-inference
changes on `main`, including the whole `internal/live` package. Those changes were
preserved. The user subsequently requested a commit, push and draft pull request.
Publication includes the live engine, shared feature extraction, dashboard/SSE
integration, replay and run-log CLI commands, documentation and their tests so
the branch builds independently. The isolation fixes are included in that scope.
Pre-existing roadmap edits and the local `.claude` directory are excluded.
The branch is intended for review against `main`; it is not merged. No roadmap
checkboxes, fault/collection behavior, model mathematics, training weights or
credentials are included in these changes.

The fix establishes API isolation and exactly-once publication for concurrent
calls on one engine, not real-network model accuracy. A live dashboard/model
validation is still separate work.
