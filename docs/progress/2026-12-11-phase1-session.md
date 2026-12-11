# Phase 1: campaign data pipeline and pilot, 11 December 2026

Status: **implementation ready for review; live pilot blocked; Phase 1 not accepted**.
No larger campaign was started. The final prospective attempt stopped at its
first normal control, before injecting any fault. No live model score is claimed.

## Scope

`feature/phase1-data` was created from `main` (`583521a`) in an isolated
worktree. The independent `feature/packet-loss` branch has commit `72f72c3`
and does not include the pending live-prediction UI PR. The original packet-loss
commit chain is preserved as `codex/packet-loss-original-base`. Existing roadmap
edits and the local `.claude` directory remain untouched in the original checkout.

## Measurements and decisions made before the final pilot

- Kubelet `/metrics/cadvisor`: 121 reads at approximately 1-second spacing.
  Positive source timestamp increments: median **14.812 s**, p95 **20.051 s**
  (130 increments). Request spacing did not establish measurement freshness.
- A separate cAdvisor was installed with base/max housekeeping 2s and dynamic
  housekeeping disabled. Its initial broad metric collection exceeded the 1.5s
  scrape timeout; CPU/memory-only collection and Kubernetes-label filtering
  reduced a subsequently observed scrape to approximately 32 ms. The final
  cadence is measured again from source timestamps during the pilot.
- AMF/SMF/UPF metrics were enabled using the pinned Open5GS 2.3.4 chart. The
  existing idempotent subscriber fix had to be preserved by a Helm post-renderer;
  the first upgrade/rollback attempt timed out on the duplicate-subscriber init
  before that fix. No collection interval from setup is labeled normal.
- Metric values, source timestamps and source `up` are acquired in one Prometheus
  query to avoid crossing a scrape boundary between independent reads. Raw metric
  snapshots are archived alongside calculated rates. Reset intervals produce
  missing rates, never a fabricated spike or zero.
- Probe start and result availability are distinct. Labels are causal: they do
  not use a probe result before completion. Unknown health remains explicit.
- A diagnostic cohort was stopped after a verified AMF reset to correct the
  acquisition path. A subsequent attempt failed before normal run 3, and another
  failed during normal run 1. These are excluded diagnostic attempts, not a
  completed 12-run pilot and not extra training/test support.
- Failed controls showed radio-link failure and a stale gNB UE context while
  N2/N4 logs remained up. CPU quota/pressure was not established as the cause:
  the lab had no CPU quota, no throttled periods in the inspected parent cgroup,
  and low observed aggregate CPU at that check. The matching upstream RLS/context
  symptom is [UERANSIM issue 780](https://github.com/aligungr/UERANSIM/issues/780).
- Resetting between runs alone did not eliminate the control failure. An owned
  headless UDP/4997 service was added for the UE-to-gNB RLS peer, preserving the
  pinned UERANSIM v3.2.6 images. With that route, **80/80 packet observations over
  607.635 s** were healthy. This is evidence for a scoped routing mitigation,
  not proof that an upstream implementation bug is fixed.
- The final pilot starts with a verified reset and repeats one after every run.
  Normal maintenance is outside normal intervals. Fault-recovery maintenance is
  timestamped, retained for inspection, and excluded from both reference feature
  variants. Post-period packet health must pass. No guard was loosened to admit
  a failed control.

## Reproduction

Follow [the campaign guide](../campaign-dataset.md) for setup, six phase labels,
counter semantics, provenance and leakage policy. The final prospective pilot
uses 3 normal, 3 AMF pod-crash, 3 UPF pod-crash and 3 packet-loss runs, 20% loss
held for 30s, 2s collection, nominal 60s baseline collection and session ID
`pilot-20261211-v4`. The printed initial estimate is 3,990 seconds (66.5 minutes),
including declared reset allowances; actual preflight/probe/reset time is reported.

Actual telemetry, source run records, CSVs, manifests, binary hashes and frozen
collector source snapshots remain outside Git. No trained weights are committed.

## Final attempt: measured results and failure

The headless qualification did **not** establish durable stability. Attempt v4
again lost its radio link during the first normal control. The CLI refused that
baseline with `baseline unverified: UE-to-UPF probe degraded during baseline`.
The record is excluded, not relabeled as an injected fault. Requested counts
were 3/3/3/3; accepted final-cohort counts are **0/0/0/0**. Earlier diagnostic
controls and one diagnostic AMF run are not pooled into this prospective cohort.

| Measurement | Observed value |
| --- | --- |
| Attempt duration, including initial reset | 351.019 s (5.85 min), stopped early |
| Initial estimate for all 12 runs | 3,990 s (66.5 min), not achieved |
| Actual capture interval, median / p95 | 2.000005 / 2.914020 s |
| Resource source interval, median / p95 | 2.000 / 2.915 s |
| Collector-missing capture attempts | 0 / 168 (0%) |
| Resource CPU feature missingness | 0.60% each (rate initialization included) |
| Resource memory feature missingness | 0% each |
| SMF session gauge missingness | 22.62% (includes initial reset) |
| SMF PDU request/success rates missingness | 23.81% each |
| UPF packet/N4 rate missingness | 2.38% each |
| AMF registration request/success rates missingness | 0.60% each |
| Registration/PDU failure counters | 100% absent; kept missing, never assumed zero |
| Accepted-cohort points per window | unavailable: no accepted runs |
| Excluded control's four full 30s windows | 15 points each; 15 distinct AMF memory source frames each |
| cAdvisor CPU median / p95 | 54.52 / 56.32 millicores |
| cAdvisor RAM median / p95 | 41.16 / 43.16 MiB |
| Prometheus CPU median / p95 | 13.24 / 14.21 millicores |
| Prometheus RAM median / p95 | 59.67 / 60.02 MiB |
| Prometheus TSDB at attempt end | 2,822,144 bytes |

Resource usage comes from distinct Metrics API frames, which are interval
averages, not instantaneous 2s peaks. Missingness includes the initial maintenance
period; it is not an estimate for a completed fault campaign. The final disk
observer snapshot (about 8s after collection ended) reported cAdvisor ephemeral
8,192 B / log 4,096 B and Prometheus ephemeral 2,781,184 B / log 4,096 B.
Rootfs usage was reported as zero by kubelet; missing disk fields remain unknown.
These snapshots are storage usage, not a disk I/O throughput benchmark.

Example timeline from the **excluded normal control**, in UTC, from first/last
observations in each segment (not exact transition instants):

| First observation | Last observation | Phase | Service | Points |
| --- | --- | --- | --- | ---: |
| 13:48:58.355 | 13:51:13.108 | normal | healthy | 66 |
| 13:51:15.108 | 13:51:19.108 | service_degraded | degraded | 3 |
| 13:51:21.108 | 13:51:27.108 | normal | unknown | 4 |
| 13:51:29.108 | 13:51:33.108 | service_degraded | degraded | 3 |
| 13:51:35.108 | 13:51:35.108 | normal | unknown | 1 |

`normal` denotes the no-injection lifecycle; unknown service is explicitly
retained and does not imply health. Probe evidence, not the injection clock,
causes the degraded segments. No fault-run timeline or held-out F1 is available.
Both leakage variants are implemented and fixture-tested; live evaluation
refuses because three clean normal runs are not available.

## Changed files and checks

- `deploy/`: pinned lab monitoring and Open5GS metrics values.
- Monitoring/setup/freshness/RLS qualification scripts, plus renderer and ownership
  fixture tests. Headless routing remains experimental; v4 disproved sufficiency.
- `scripts/campaign.py`, `campaign_data.py`, `report-campaign.py`: parameterized
  campaign planning, independent metric/probe capture, CSV/hash manifests,
  causal phases/rates, missingness, paired feature checks and archive-only reports.
- `internal/corepulse/faults.go` and `injection_time_test.go`: deletion request
  and acceptance boundaries, with failure tests. Existing guards are unchanged.
- README and `docs/campaign-dataset.md`: reproduction, schemas and limits.

Validation: `gofmt -w cmd internal`, `go test ./...`, `go vet ./...`,
`python3 -m unittest discover -s scripts/tests -p 'test_*.py'`, `ruff check ml`,
and `pytest ml`. Fixture tests never contact the cluster. Full ML suite: 180 tests.
The data/report fixtures cover counter resets, causal probe availability, all six
phases, stale/outage handling, distinct source frames, hash changes, training-only
fitting and paired prediction metrics. The retained archive can be rebuilt with:

```bash
python3 scripts/report-campaign.py \
  /mnt/d/CodexTools/CorePulse-phase1-20261211/pilot-v4 \
  --generator /mnt/d/CodexTools/CorePulse-phase1-20261211/pilot-v4-generator
```

The failed v4 capture predates the new campaign-run-list hash field; the report
marks that membership hash unverified. Observation bytes and frozen collector
hashes are verified. No missing provenance is retroactively claimed. Diagnostic
exports remain outside the accepted dataset. The current runner also collects
disk snapshots itself; v4 used the separate observer with the same namespace filter.

## Branch disposition and next step

`feature/packet-loss` remains separate and unmerged in [draft PR #89](https://github.com/lazypanic999/CorePulse/pull/89). The UPF image has `/sbin/tc`
and its default `fq_codel` qdisc was inspected, but three live injection/rollback
runs have **not** passed. Publishing a draft PR does not qualify it for merging.
`feature/phase1-data` stays based on main; the conditional rebase is deferred
until packet-loss validation and its separate main merge actually happen.

After the last failed control, the owned service recovery completed with two
consecutive healthy 2/2 packet checks; UPF had its default `fq_codel`, no netem
fault. This is a point-in-time recovery check, not a sustained stability claim.

The next required work is to resolve/qualify the pinned UERANSIM radio-link
failure, then repeat the complete predeclared 12-run pilot. An upstream fix in
UERANSIM PR 790 is a candidate to assess, not a change silently included here.
Do not relax the baseline guard, shorten observation merely to hide the failure,
merge packet loss, select a larger cohort or start Phase 2 on these controls.
Stop here for pilot review; the larger campaign size remains the owner's decision.
