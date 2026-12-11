# Packet-loss fault

`corepulse packet-loss` drops a fixed share of user-plane packets at the UPF for
a bounded time, then removes the fault and verifies that it is gone. It is the
second fault type after `pod-crash` and uses the same ownership, preflight,
checkpoint and service-observation path.

> **Lab status:** implemented and covered by offline tests with a simulated
> `tc`. It has not yet been run against the live lab. Check the
> [prerequisites](#prerequisites) before the first `--apply`.

## What it changes

```bash
./corepulse packet-loss --target upf --loss 10 --duration 60s          # dry-run plan
./corepulse packet-loss --target upf --loss 10 --duration 60s --apply  # run it
```

With `--apply`, CorePulse runs this inside the current UPF pod:

```bash
tc qdisc add dev ogstun root handle cf01: netem loss 10%
```

`ogstun` is the UPF's tunnel device. Downlink user-plane packets leave the UPF
through its egress queue, and that includes the replies to the service probe's
UE-to-UPF ping. PFCP (N4) and NGAP (N2) traffic do not use `ogstun`, so the
control plane is not touched. The roadmap's wording said "N3"; strictly, the
loss is applied to downlink user-plane packets just before GTP-U
encapsulation, not on the N3 wire itself.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--target` | none | Only `upf` for now |
| `--loss` | none | Percent of egress packets to drop, greater than 0 and at most 100, at most two decimals |
| `--duration` | `60s` | How long the loss stays, 10 s to 10 min |
| `--apply` | off | Without it the command prints the plan and contacts nothing |
| `--session-id`, `--runs-dir` | | As for `pod-crash` |

## Prerequisites

The image must contain `tc` (iproute2), and the container must be allowed to
change qdiscs (`CAP_NET_ADMIN`; the UPF already needs it to create `ogstun`).
This read-only command shows whether both hold and what the device carries now:

```bash
kubectl --context open5gs-lab exec deploy/open5gs-upf -n open5gs -- tc qdisc show dev ogstun
```

A healthy starting point prints one root qdisc with handle `0:`, such as
`qdisc noqueue 0: root refcnt 2` or `qdisc fq_codel 0: root ...`. If `tc` is
missing, CorePulse refuses before changing anything; adding it would mean a
custom UPF image, which is outside this repository.

## Safety model

Before any change, the run needs:

- shared [collection ownership](collection-ownership.md) as `packet-loss:upf`;
- the exact `open5gs-lab` context, a healthy UE-to-UPF ping, the six ready
  essential workloads and observed N2/N4 readiness, as for `pod-crash`;
- the UPF pod resolved through its exact Pod â†’ ReplicaSet â†’ Deployment UID chain;
- `ogstun` showing only the kernel default root qdisc (handle `0:`) and no
  netem anywhere. Anything else is refused and left untouched;
- a written first checkpoint.

`tc qdisc add` cannot replace an existing root qdisc, so a concurrent change
fails instead of being overwritten. After adding, CorePulse reads the qdisc back
and checks the handle and the loss value before the hold starts.

Rollback is attempted whenever the add was attempted: after the hold, after a
failed or unverified add, after a checkpoint write failure, and after `Ctrl+C`
or `SIGTERM`. It:

1. re-resolves the UPF pod. If its UID changed, the qdisc disappeared with the
   old network namespace; CorePulse confirms the new pod's `ogstun` is default
   and marks the run `pod_replaced`;
2. deletes the root qdisc only if it is CorePulse's own `cf01:` netem. A
   different qdisc is never deleted; the run becomes `rollback_unverified`;
3. reads the qdisc back until the default root returns, with up to three
   attempts.

A checkpoint that cannot be written never blocks the rollback. The lab is
restored first and the write error is reported afterwards.

If rollback cannot be verified, the command exits 1 with
`packet loss may still be active`, and both the output and the record carry the
exact manual command:

```bash
kubectl --context open5gs-lab exec pod/<upf-pod> --namespace open5gs -- tc qdisc del dev ogstun root handle cf01:
```

A `SIGKILL` cannot be handled. In that case the record stays at its last
checkpoint (`injected` or `held`) and the ownership marker stays in place, as
for other killed runs. Check `ogstun` with the read-only command above and run
the manual command if CorePulse's netem is still there.

`Ctrl+C` in a terminal also reaches a `kubectl` child that is running at that
moment. A rollback step interrupted this way is retried, but avoid pressing
`Ctrl+C` again while the rollback is running.

## Run outcomes

| `status` | Meaning | Usable as data |
| --- | --- | --- |
| `recovered` | Loss held for the full duration and removal verified on the same pod | After service observation, if the usual quality gates pass |
| `interrupted` | Hold ended early by a signal; removal verified | No, excluded |
| `injection_failed` | `tc add` failed or the applied qdisc could not be verified; device verified default afterwards | No, excluded |
| `pod_replaced` | The UPF pod changed during the run | No, excluded |
| `rollback_unverified` | Removal could not be confirmed | No; check the lab |

After a verified removal the run continues like a `pod-crash` run: up to six
UE-to-UPF probes, resource samples after each, then protocol events. The
record's `fault_removed_at` marks the rollback time, and `ended_at` closes after
service observation. The exit code follows `pod-crash`: 0 when the service
recovers, 2 when it does not or N2 was lost.

## Record fields

Besides the shared [run record](run-record.md) fields, a packet-loss record has
`deployment`, `deployment_uid`, `pod`, `pod_uid`, `device`, `loss_percent`,
`duration_seconds`, `qdisc_before`, `qdisc_applied`, `injected_at`,
`rollback_command`, and a `rollback` object with `status` (`removed`,
`pod_replaced` or `unverified`), `attempted_at`, `verified_at`, `qdisc_after` and
any `detail`. `interrupted`, `interrupted_at` and `injection_error` appear only
when they apply. Phases run `prepared` â†’ `injection_attempted` â†’ `injected` â†’
`held` â†’ `rollback_attempted` â†’ `fault_removed`, then the shared service phases.

## Data and models

Clean packet-loss runs carry `packet_loss:upf` in the curated `dataset` CSV.
No model label space includes the new class yet, so `windows` and `sequences`
leave these runs out of model inputs and count them in `excluded_scenario_runs`.
Existing training and evaluation inputs stay on their three classes.

Adding the class to training is a separate step that touches the window CSV,
the Python pipeline, the artifact schema and evaluation snapshots. It should
follow once enough clean runs exist at several loss levels, so one loss value
cannot stand in for the whole class.

## Not done yet

- A first run against the live lab, including a check of `tc` in the UPF image.
- Dashboard controls.
- The gNB side, `high_latency` and `sctp_drop`.
