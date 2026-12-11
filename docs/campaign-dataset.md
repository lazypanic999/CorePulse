# Phase-1 campaign datasets

The canonical outputs are `samples.csv`, `windows.csv` and
`dataset-manifest.json`. Prometheus is a short-lived collection buffer, not the
dataset archive. No live telemetry, run records or model weights belong in Git.

**Live acceptance is blocked:** the 11 December pilot failed a normal packet-path
control before fault injection. See [the measured report](progress/2026-12-11-phase1-session.md).
The setup below is a lab workflow under review, not a qualified campaign recipe.

## Collection prerequisites

Use the isolated `open5gs-lab` context and `open5gs` namespace. Run the existing
`doctor` before collection. Build the CLI on the same host as the kubeconfig.
The campaign never selects arbitrary deployments: fault targets are AMF/UPF
pod crashes and UPF packet loss, through existing guarded CLI entry points.
`corepulse-monitoring` is outside the target namespace and allowlists.

Measure source timestamps before changing collection:

```bash
python3 scripts/measure-metric-freshness.py --samples 121 --interval 1 \
  --output /path/outside/git/kubelet-freshness.json
```

The measurement reads explicit millisecond timestamps from kubelet's cAdvisor
CPU series once per second and deduplicates repeated timestamps independently
per pod/container/cgroup identity. It reports median/p95 of positive source
increments, actual read intervals, regressions and failed reads. Unchanged values
are not evidence of stale data. No valid timestamps means unavailable, not zero.

If the actual source is too slow, the optional monitoring stack uses a dedicated
cAdvisor (`housekeeping_interval=2s`, maximum 2s, dynamic housekeeping disabled).
Prometheus scrapes every 2s and applies namespace filtering before ingestion.
The privileged cAdvisor has read-only host mounts for this single lab node;
do not deploy this lab manifest onto a shared/production cluster.

```bash
COREPULSE_BIN=/absolute/corepulse bash scripts/setup-campaign-monitoring.sh --apply
# Optional experimental route; it did not eliminate the observed radio failure:
COREPULSE_BIN=/absolute/corepulse python3 scripts/configure-rls-headless.py --apply
COREPULSE_BIN=/absolute/corepulse bash scripts/recover-service.sh
kubectl --context open5gs-lab -n corepulse-monitoring port-forward \
  --address 127.0.0.1 svc/corepulse-prometheus 18790:9090
```

Setup acquires the existing shared ownership marker. The pinned Helm chart
overlay enables AMF/SMF/UPF metrics, preserving the existing idempotent subscriber
fix through a post-renderer. This helper requires Python 3 with PyYAML. No
Prometheus Operator or paid service is required. Prometheus has 7-day/512 MB
retention limits and a 1 GiB ephemeral volume; pod replacement can erase it.
The CSV/manifest archive is independent of this ephemeral storage.

## Plan and run

First run without `--apply` to print counts and the duration estimate. The
estimate includes declared reset allowances; actual readiness waits can take
longer. Failed prerequisites stop the campaign instead of skipping checks.

```bash
python3 scripts/campaign.py --binary /absolute/corepulse \
  --packet-loss-binary /absolute/corepulse-with-packet-loss \
  --normal 3 --amf 3 --upf 3 --packet-loss 3 \
  --interval 2 --normal-seconds 60 --loss-seconds 30 --loss-percent 20 \
  --session-id pilot-20261211 --output /path/outside/git/pilot
# Repeat the same command with --apply to run the pilot.
```

The separate packet-loss binary is transitional while that feature is validated
on its own branch. After merging it, both paths can name the same binary.
Every run has a healthy doctor preflight, a pre-injection observation period,
the existing baseline/fault command, and a post period. Fault runs reset the
service through the existing owned recovery helper before the next preflight.
An interrupted or unverified source run is excluded; an incomplete campaign is
reported as failed, never silently inflated to the requested counts.

The pinned UERANSIM v3.2.6 lab exhibited radio-link loss with a retained gNB UE
context after approximately eight minutes without a reset. The prospective pilot
protocol therefore performs a verified reset after **every** run, including
normal runs. Normal inter-run maintenance is outside the labeled interval;
fault-recovery maintenance is retained with explicit timestamps/masks and excluded
from the paired reference check. This bounds session age, rather than claiming
an upstream radio-link bug is fixed. New-pod Metrics API coverage may warm up for
up to 90s; packet/protocol/context/ownership failures are never retried away.
The final post-period probe must pass before a run qualifies as clean.

Related upstream symptom: [UERANSIM issue 780](https://github.com/aligungr/UERANSIM/issues/780).
This link supports the symptom comparison, not a proven cause for this lab.
The scoped RLS helper adds an owned headless UDP service and changes only the
UE's gNB search address, preserving the pinned image and remaining configuration.
This removes the radio-link simulation's ClusterIP translation from the path.
Its effect must be qualified with real packet observations; it is not a source
patch for UERANSIM. Reapplying the lab's original UE chart can overwrite that
ConfigMap change, so rerun the helper and verified reset afterward.

## Schema 1

`samples.csv` has one row per actual collection attempt attributed to a campaign
run. Times are UTC Unix seconds. Run/session/scenario, observation time, phase,
service state, collector status and per-feature source timestamps are metadata.
The separate campaign run ID is linked to the original CorePulse run ID and the
exact source record SHA-256 in the manifest. Values are numeric or blank; zero
is an observation, blank is missing. No interpolation or forward-filled feature
rows are generated to pretend that the requested cadence was achieved.

Resource features are CPU cores derived from cumulative CPU seconds and memory
working set bytes for AMF, SMF, UPF, gNB and UE. Protocol features include AMF
registration request/success/failure rates, registered UE count, SMF active
sessions and PDU creation rates, UPF N3 packet rates and N4 request rates.
Only metrics actually returned by healthy sources are included. Uninstantiated
label series remain missing; they are not interpreted as zero events.

For counters, rate is `(new-old)/(new_source_time-old_source_time)`. The first
observation, repeated/non-increasing source time, a reset, stale data or a gap
longer than the freshness budget produces no rate. A reset is recorded
separately; it never creates a negative rate, a zero event rate, or a spike.
Old series identities are not joined to a replacement pod's new identity.
Raw counter levels are never fitted features.

`windows.csv` contains up to 30-second aggregates. A phase change closes the
current window, so a short degraded period is not hidden by a majority vote.
Windows never cross run boundaries. Each row includes actual/expected point
counts, unknown-service and missing-collector counts, retained source means
and per-feature missing ratios and distinct source-timestamp counts. Repeated
reads of one source frame never increase that feature's source-point count.
Missing ratios and count columns are metadata.
This schema is distinct from the older `corepulse windows` schema; do not feed
it into old loaders without an explicit adapter.

## Six phase labels

| Phase | Evidence |
| --- | --- |
| `normal` | A verified normal experiment; no injected fault |
| `pre_injection` | A fault run before confirmed injection acceptance |
| `injection_active` | Injection accepted, no recorded removal/replacement boundary yet |
| `service_degraded` | A fresh, observed degraded UE-to-UPF probe, regardless of injection phase |
| `recovering` | Removal/replacement recorded; service recovery not yet freshly confirmed |
| `recovered` | Recovery helper verified the packet path and a fresh healthy probe is available |

Observed degradation takes precedence over lifecycle labels. The window retains
`injection_active_points`, so this precedence does not erase whether a fault
was still active. Probe observations expire 6s after result availability. Missing, future or stale
probes yield `service_state=unknown`; injection alone never establishes
degradation. A missing probe is never automatically labeled healthy.

The CLI's original `checked_at` marks the start of the probe, not completion.
The campaign records completion separately. For pilot captures predating that
field, the first append-only observation containing the result is its conservative
availability upper bound (within the capture interval). It is computed across
the whole archive and is never refreshed by a new run boundary. Results are not
attributed to observations made before they were available. Both the immutable
collector source hash and the final export implementation hash are retained.

For pod crash, `injection_requested_at` and `injected_at` bracket the deletion
API call. Acceptance time is not the exact instant the process stopped. Pod
replacement marks the removal boundary, distinct from packet recovery. Packet
loss uses its own injection and verified removal timestamps. The observation
grid introduces additional phase-transition timing uncertainty; both source
event times and collection times remain available.

## Leakage policy and paired evaluation

The explicit high-risk list is registered UE count/drop, active session count,
observed pod count and counter-reset count. Restart counts, readiness, process
uptime, scrape `up`, pod identity, target, timestamps, phase, masks and source
availability are also fault-revealing; they are metadata and never fitted.
Probe evidence used to derive the labels is excluded from both feature sets.
CPU/memory can still reflect replacement effects; the ablation is not proof
that all shortcuts have been eliminated.

`feature-ablation.json` always reports `with_leakage` and `without_leakage` on
the same held-out rows when sufficient clean runs exist; otherwise it explicitly
reports unavailable, with no fabricated scores. This Phase-1 plumbing check uses a fixed z-score rule
(threshold 3), fitted on all but the last clean normal run. The last normal run
and every fault run are held out. Imputation/scaling use training rows only;
all-missing training features are dropped. Collector-missing windows abstain
and coverage is reported; monitoring failure is never scored as an anomaly.
Abstained fault windows still count as missed recall, matching the existing Go
evaluation policy. Manual reset windows are excluded identically from both
variants and their counts are explicit; reset effects are not evidence that the
original injected fault was detected.
The task is injected-fault scenario detection, not a claim that every labeled
instant had a broken packet path. The single-session pilot is not a final
Phase-2 benchmark and reports no neural-model score.

The pilot report contains collection/source interval median/p95, missingness,
point counts, duration, a phase timeline and infrastructure usage evidence.
Do not run a larger campaign until the pilot has been reviewed.
