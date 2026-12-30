# Installation architecture

[Quickstart](../README.md) | [Configuration](configuration.md) | [Operations](operations.md)

## Design choice: declarative provider configuration

Bicep defines the Azure infrastructure. Kustomize components define the Azure
workload settings. The CLI connects them: it collects settings, previews changes,
requests approval, provisions resources, and runs the installation.

Keeping workload settings in YAML makes them reviewable without reading the
installer code.

| Layer | Responsibility |
| --- | --- |
| Upstream Substrate | Base manifests, CRDs, certificates, release images, and workload deployment |
| [Azure Blob plugin](https://github.com/agent-substrate-plugins/objectstore-azure-blob) | Object-store sidecars, their workload identity, and their kustomize components |
| [Azure components](../deploy/README.md) | ACR access, PostgreSQL, telemetry, and demo scheduling |
| [Bicep](../infra) | AKS, ACR, Blob containers, identities, and permissions |
| Installer CLI | Configuration, approval, validation, sequencing, and diagnostics |

## Azure resources

Each installation's [Bicep templates](../infra) create one resource group. Every
grant is scoped to the resource it covers, and Blob access uses workload
identity rather than account keys.

```mermaid
flowchart LR
    you(["You<br/>(operator and upload<br/>identity by default)"])

    subgraph rg["Dedicated resource group"]
        acr[("Container Registry<br/>Basic")]
        subgraph aks["AKS cluster"]
            direction TB
            sys["system pool"]
            vm["microvm pool<br/>tainted for sandboxes"]
        end
        subgraph sa["Storage account"]
            snaps[("snapshots")]
            assets[("assets")]
        end
        node_id["node-store identity<br/>(atelet)"]
        ctl_id["control-store identity<br/>(ate-api-server)"]
    end

    you -- "AKS RBAC Cluster Admin" --> aks
    you -- "AcrPush · import" --> acr
    you -- "publish runtime assets" --> assets
    aks -- "kubelet AcrPull" --> acr
    node_id -- "read/write" --> snaps
    node_id -- "read" --> assets
    ctl_id -- "read/write" --> snaps
```

The registry grants (`AcrPush` and Container Registry Data Importer and Data
Reader) and Storage Blob Data Contributor on the assets container go to the
upload identity (`--identity-object-id`). The operator (`--operator-object-id`)
gets only AKS RBAC Cluster Admin. Both default to the signed-in user. An
optional snapshot reader gets read-only access to the snapshots container. See
[Azure identity and permissions](configuration.md#azure-identity-and-permissions).

## Optional external volumes

Without `--enable-external-volumes`, a new installation skips external CSI.
With that flag, Azure Files is the default driver. Add `--disable-azure-files`
to supply your own driver instead.

The Azure Files integration adds a private PremiumV2_LRS FileStorage account and
a federated controller identity through [Bicep](../infra/azure-files.bicep).
The [network module](../infra/nfs-network.bicep) places both pools in the
installation's VNet, grants the AKS identity Network Contributor on that VNet
and links the private Files DNS zone. The AKS managed Files add-on stays
disabled. The installer imports the node driver by digest into ACR and renders the
[Azure Files component](../deploy/components/azure-files) against the pinned
upstream `v1.35.11` Linux manifests. The controller uses a projected workload
identity token so admission does not strip its Substrate serving certificate.

After `ate-setup` installs the CRDs and signers, the installer applies the
Service before the controller, then waits for the controller and node pods and
kubelet registration. A failed rollout leaves the full install retryable.
The driver serves two paths:

- `ate-api-server` calls the controller through Envoy over mTLS. `atelet`
  uses the default node socket and mounts under `/var/lib/ate`. Each external
  actor volume gets a share on first resume, without a Kubernetes PVC.
- The upstream provisioner handles `substrate-azurefile` PVCs. The registrar
  connects kubelet to the same node driver. The resizer and snapshotter remain
  on the controller. Kubernetes' default StorageClass does not change.

The node plugin mounts NFS 4.1 over the private endpoint without Azure
credentials. `networkEndpointType: privateEndpoint` prevents the driver
from configuring service endpoints on the subnet. Bicep owns networking.

New installations manage shares through FileREST with workload identity
(`useDataPlaneAPI: "oauth"`). The v1.35.11 controller omits the NFS protocol
on this path. The installer builds the controller from
[master commit dd2747c0](https://github.com/kubernetes-sigs/azurefile-csi-driver/commit/dd2747c070931effbbfce02fca32453a1e3716c3)
with [the NFS fix](https://github.com/kubernetes-sigs/azurefile-csi-driver/pull/3512)
using ko and the digest-pinned v1.35.11 runtime base. It records the resulting
ACR digest and keeps v1.35.11 on the nodes. Saved ARM installations keep the
release controller. Both modes disable shared keys and use the same NFS mounts.
See [configuration](configuration.md#external-csi-volumes-preview).

## Implemented today versus target architecture

Today, the installer needs exact upstream and plugin commits; by default the
upstream commit is a tagged release. It renders the plugin's components and the
Azure components into a private copy of that source and invokes its
`ate-setup`. By default it imports the release's published images; runtime
assets and the client must match the same revision.

`ate-setup` still assumes Google Cloud Storage on any cluster other than kind,
so the installer applies the microVM SandboxConfig itself and passes
placeholder values for the GCS snapshot transfer account, which only the
replaced in-tree sidecar would read. Upstream
[agent-substrate/substrate#3651](https://github.com/agent-substrate/substrate/pull/3651)
proposes `--storage-backend=external` and `--component` for out-of-tree
providers; the installer should move to them once released, without rewriting a
source checkout.

> [!IMPORTANT]
> There is no supported standalone Kustomize, Helm, or GitOps installation yet;
> [#25](https://github.com/Azure/substrate-aks/issues/25) tracks one. `kubectl kustomize deploy` is not an installation command.

## Current deployment flow

```mermaid
flowchart TB
    upstream["Pinned upstream manifests"]
    plugin["Azure Blob plugin components"]
    azure["Azure components<br/>(deploy/components)"]
    settings["Installation settings"]
    render["In-memory rendering"]
    checkout["Managed source checkout"]
    setup["Upstream ate-setup"]
    k8s["Kubernetes workloads"]

    upstream & plugin & azure & settings --> render --> checkout --> setup --> k8s
```

The components are embedded in the binary; no external Kustomize executable is
needed. Upstream `ate-setup` handles the base installation and component redeploys.

| Azure setting | Result |
| --- | --- |
| Snapshot storage | The plugin's Blob sidecars with separate node and control-plane identities |
| MicroVM assets | Content-addressed blobs in the assets container, served by the node sidecar |
| Actor image access | Native AKS ACR credential provider using the node's identity |
| PostgreSQL | One replica with a 32 GiB Azure Disk; no backups or HA (managed PostgreSQL: [#2](https://github.com/Azure/substrate-aks/pull/2)) |
| Telemetry | GKE monitoring removed; exporters disabled (managed monitoring: [#14](https://github.com/Azure/substrate-aks/pull/14)) |
| Demo workers | Scheduled on the dedicated microVM node pool |

The sandbox runtime assets are adapted separately in Go. The counter demo
stores snapshots under ate-api-server's cluster-wide snapshot location.
Renderer inputs and compatibility checks live in
[`deploy/render.go`](../deploy/render.go) and
[`internal/installer/manifests.go`](../internal/installer/manifests.go).

## Checks outside Kustomize

The installer checks resource ownership, image availability, asset checksums,
KVM support, certificates, and workload readiness. Rendering valid YAML alone
does not establish that the cluster can run microVMs.

Managed source checkouts are verified before reuse. Do not edit them; change
the source components instead. An incompatible upstream structure or unexpected
local edit stops installation rather than applying an unreviewed patch.

## Scope and lifecycle boundaries

Each installation gets a new cluster in a dedicated resource group. Teardown
deletes that entire group, not just Substrate. The installation ID links the
configuration, local state, and resource tags; it is not an access credential.

Existing-cluster installation, application-only uninstall ([#10](https://github.com/Azure/substrate-aks/issues/10)), and
recovery from a fresh workstation are not implemented. Each installation's settings and local
state are saved by name in the user state directory; keep them while the
installation exists, because they contain more than disposable build cache.

See [configuration](configuration.md) for permissions and network exposure, and
[operations](operations.md#retry-and-teardown) for retries and deletion.
