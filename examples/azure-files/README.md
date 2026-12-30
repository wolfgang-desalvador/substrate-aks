# Dynamic Azure Files volumes for Substrate v1.0.0

Each actor gets its own 32 GiB NFS 4.1 share on first resume. The Azure Files CSI
driver creates it from the `substrate-azurefile` StorageClass. Substrate calls
CSI directly; actor volumes do not create PVs or PVCs. Ordinary pods use
the same driver through Kubernetes' external provisioner and kubelet.
Deleting the actor deletes its share. Suspend and resume keep the same share.

## Install

Use a new `substrate-aks` installation with `--enable-external-volumes` and `--with-demo`.
For example, from the repository root:

```sh
bin/substrate-aks setup files-demo --enable-external-volumes --with-demo --skip-context-handoff
```

Run the exports printed by setup so `KUBECONFIG` points to its private
kubeconfig and `kubectl ate` is on `PATH`. You also need Bash, `jq`, `envsubst`
and `curl` for the actor example. Run the commands below from `examples/azure-files`.

[Setup](../../infra/azure-files.bicep) creates a separate PremiumV2_LRS
FileStorage account with public access and shared keys disabled. The controller
manages shares through FileREST using workload identity and OAuth. Nodes
mount NFS over a private endpoint without transport encryption. The actor and
PVC checks each allocate a billable 32 GiB share. Delete them when finished.

The [Azure Files component](../../deploy/components/azure-files) runs the
controller built from upstream commit `dd2747c0` and the v1.35.11 node plugin
in `kube-system` instead of the AKS managed Files add-on. The controller
includes the [NFS FileREST fix](https://github.com/kubernetes-sigs/azurefile-csi-driver/pull/3512).
Node plugins serve both kubelet and `atelet`. Envoy authenticates
the Substrate API server over mTLS. Use actor volume names up to 16 characters:
this driver truncates share names longer than 63 characters.

## Check ordinary Kubernetes PVCs

The test pod writes and reads a file on a separate dynamically provisioned share.
Use a namespace where `azurefile-check` is unused. Delete the pod and claim
afterwards to release that share.

```sh
kubectl create -f pvc.yaml
kubectl wait --for=jsonpath='{.status.phase}'=Succeeded pod/azurefile-check --timeout=3m
kubectl logs azurefile-check  # mounted
kubectl delete -f pvc.yaml
```

## Create a template and test

Reuse the installed demo image and worker pool. Register this second template
once, without changing the original counter template:

```sh
export COUNTER_IMAGE=$(kubectl ate get actor-template counter-microvm \
  -a ate-demo-counter-microvm -o json | jq -er '.containers[0].image')
envsubst '${COUNTER_IMAGE}' <counter.yaml | kubectl ate --preview create actor-template -f -
bash test.sh files-review
```

Use a fresh actor name for each test. `test.sh` checks that Azure reports the
share named in the actor's CSI volume ID. It writes `/home/counter/a.txt`,
suspends synchronously, resumes and checks the same volume ID. With
`SNAPSHOT_FIDELITY_VOLUMES`, only the file count should advance:

```text
preserved memory count: 1 | preserved file counter: 1 | preserved rootfs counter: 1
preserved memory count: 1 | preserved file counter: 2 | preserved rootfs counter: 1
```

The test leaves the actor and share for inspection:

```sh
kubectl ate --preview get actor files-review -a ate-demo-counter-microvm -o yaml
kubectl -n kube-system get deployment/csi-azurefile-controller daemonset/csi-azurefile-node
kubectl get csidriverconfig file.csi.azure.com -o yaml
kubectl get storageclass substrate-azurefile -o yaml
```

Delete the actor **before** removing the driver or its identities:

```sh
kubectl ate delete actor files-review -a ate-demo-counter-microvm
kubectl ate delete actor-template counter-azurefile -a ate-demo-counter-microvm
```

The [installation teardown](../../README.md#tear-down) deletes the entire
resource group, including this example's storage account and identities.
