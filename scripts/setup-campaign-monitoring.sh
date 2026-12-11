#!/usr/bin/env bash
set -Eeuo pipefail
root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ "${1:-}" != --apply || "$#" != 1 ]]; then
  echo 'Plan: enable AMF/SMF/UPF metrics and install isolated 2s monitoring.'
  echo 'Run with --apply only after a measured kubelet freshness check.'
  exit 0
fi
source "$root/scripts/ownership.sh"
corepulse_hold campaign-monitoring "${BASH_SOURCE[0]}" "$@"
[[ "$(kubectl config current-context)" == open5gs-lab ]] || { echo 'Requires open5gs-lab' >&2; exit 1; }
chart="${COREPULSE_OPEN5GS_CHART:-$HOME/.cache/helm/repository/open5gs-2.3.4.tgz}"
[[ -f "$chart" ]] || { echo 'Pinned open5gs-2.3.4.tgz required' >&2; exit 1; }
expected=1c5552e85e327698bdf7d09fa488fcade03d314cba8dd397388c65e2a94e2c0b
actual="$(sha256sum "$chart" | cut -d ' ' -f 1)"
[[ "$actual" == "$expected" ]] || { echo 'Pinned lab chart hash mismatch; refusing upgrade' >&2; exit 1; }
helm --kube-context open5gs-lab upgrade open5gs "$chart" -n open5gs --reuse-values \
  -f "$root/deploy/open5gs-metrics-values.yaml" --post-renderer "$root/scripts/campaign-helm-renderer.py" --atomic --wait --timeout 5m
kubectl --context open5gs-lab apply -f "$root/deploy/campaign-monitoring.yaml"
kubectl --context open5gs-lab rollout status daemonset/corepulse-cadvisor -n corepulse-monitoring --timeout=300s
kubectl --context open5gs-lab rollout status deployment/corepulse-prometheus -n corepulse-monitoring --timeout=300s
