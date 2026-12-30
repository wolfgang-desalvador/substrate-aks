#!/usr/bin/env bash
set -euo pipefail

actor=${1:?Provide a new actor name}
space=ate-demo-counter-microvm
record="$(dirname "${KUBECONFIG:?Set KUBECONFIG to the installation kubeconfig}")/installation.json"
subscription=$(jq -er '.azure.subscriptionId' "$record")
group=$(jq -er '.azure.resourceGroup' "$record")
account=$(kubectl get storageclass substrate-azurefile -o json |
    jq -er 'select(.provisioner == "file.csi.azure.com" and .parameters.protocol == "nfs") | .parameters.storageAccount') ||
    { echo "Expected an Azure Files NFS StorageClass" >&2; exit 1; }

kubectl ate --preview create actor "$actor" -a "$space" --template counter-azurefile
kubectl ate resume actor "$actor" -a "$space"
volume_id() {
    kubectl ate --preview get actor "$actor" -a "$space" -o json |
        jq -er '.status.externalVolumes.volumes[] | select(.name == "data" and .volumeType == "file.csi.azure.com") | .storageVolumeId'
}
volume=$(volume_id)
IFS='#' read -r rg storage share rest <<<"$volume"
if [[ "$rg" != "$group" || "$storage" != "$account" || -z "$share" ]]; then
    echo "Unexpected Azure Files volume ID: $volume" >&2
    exit 1
fi
az storage share-rm show --subscription "$subscription" -g "$group" \
    --storage-account "$account" -n "$share" --query '{share:name,quotaGiB:shareQuota,protocol:enabledProtocols}' -o json |
    jq -e 'if .protocol == "NFS" and .quotaGiB == 32 then . else error("expected a 32 GiB NFS share") end'

log=$(mktemp)
kubectl ate proxy actor "$actor" -a "$space" 0:80 2>"$log" &
proxy=$!
cleanup() {
    if kill -0 "$proxy" 2>/dev/null; then
        kill "$proxy"
    fi
    wait "$proxy" || true
    cat "$log" >&2
    rm -f "$log"
}
trap cleanup EXIT
deadline=$((SECONDS + 45))
until port=$(sed -nE 's/^Proxying 127\.0\.0\.1:([0-9]+) .*/\1/p' "$log") && [[ -n "$port" ]]; do
    if ! kill -0 "$proxy" 2>/dev/null || (( SECONDS >= deadline )); then
        echo "Actor proxy did not start" >&2
        exit 1
    fi
    sleep 0.2
done
check_counter() {
    local result
    result=$(curl -fsS --max-time 120 -X POST "http://127.0.0.1:$port/")
    echo "$result"
    if [[ "$result" != "preserved memory count: 1 | preserved file counter: $1 | preserved rootfs counter: 1" ]]; then
        echo "Expected only the Azure Files counter to persist (file count $1)" >&2
        exit 1
    fi
}
check_counter 1
kubectl ate suspend actor "$actor" -a "$space" --mode=sync
kubectl ate resume actor "$actor" -a "$space"
check_counter 2
if [[ "$(volume_id)" != "$volume" ]]; then
    echo "The share changed on resume" >&2
    exit 1
fi
echo "Verified persistence on $account/$share. Actor $actor retained for review."
