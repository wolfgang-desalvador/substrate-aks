package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Azure/substrate-aks/deploy"
)

const (
	azureFilesManifest    = "substrate-azure-files.yaml"
	azureFilesTag         = "v1.35.11"
	azureFilesImageSource = "mcr.microsoft.com/oss/v2/kubernetes-csi"
	// Master with #3512, which sends EnabledProtocols=NFS to FileREST.
	azureFilesControllerCommit = "dd2747c070931effbbfce02fca32453a1e3716c3"
	azureFilesControllerName   = "azurefile-controller"
)

func azureFilesSource() Source {
	return Source{
		Repository: "https://github.com/kubernetes-sigs/azurefile-csi-driver.git",
		Tag:        azureFilesTag,
		Commit:     "2c1a69c295c5aa34927830a8a1d54c56998b0d70",
	}
}

func azureFilesImage() releaseImage {
	return releaseImage{Name: "azurefile-csi", Digest: "sha256:f4369294d2b78fd9f842bea7f0585ee5a165a2f1f2b7d9fed1ffd67aaa626ab7"}
}

func (a App) buildAzureFilesController(ctx context.Context, ko, repo string, koEnv []string) (string, error) {
	root, err := os.MkdirTemp(a.Config.workspace(), "azurefile-controller-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(root)
	source := Source{Repository: azureFilesSource().Repository, Commit: azureFilesControllerCommit}
	if err := a.fetchSource(ctx, root, source); err != nil {
		return "", err
	}
	// Keep the release image's runtime tools, replacing only the controller entrypoint.
	base := azureFilesImage()
	target := repo + "/" + azureFilesControllerName
	env := append(append([]string{}, koEnv...), "KO_DOCKER_REPO="+target,
		"KO_DEFAULTBASEIMAGE="+azureFilesImageSource+"/"+base.Name+"@"+base.Digest)
	const pkg = "sigs.k8s.io/azurefile-csi-driver/pkg/azurefile"
	flags := "-X " + pkg + ".gitCommit=" + source.Commit + " -X " + pkg + ".driverVersion=v1.36.0-master"
	output, err := a.Runner.Run(ctx, Command{
		Dir: root, Env: env,
		Args: []string{ko, "build", "--bare", "--tags", source.Commit, "--ldflags", flags, "./pkg/azurefileplugin"},
	})
	if err != nil {
		return "", err
	}
	return pluginDigestReference(string(output), target, source.Commit)
}

var azureFilesSidecarNames = []string{"csi-node-driver-registrar", "csi-provisioner", "csi-resizer", "csi-snapshotter", "livenessprobe"}

func validateAzureFilesSidecars(pins map[string]string) error {
	if len(pins) != len(azureFilesSidecarNames) {
		return fmt.Errorf("expected %d Azure Files sidecar digests from the images stage, got %d", len(azureFilesSidecarNames), len(pins))
	}
	for _, name := range azureFilesSidecarNames {
		image := azureFilesImageSource + "/" + name
		if !digestPattern.MatchString(image + "@" + pins[image]) {
			return fmt.Errorf("missing or invalid saved Azure Files sidecar digest for %s", image)
		}
	}
	return nil
}

func (a App) azureFilesManifests(ctx context.Context) ([]byte, error) {
	root, err := os.MkdirTemp(a.Config.workspace(), "azurefile-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	if err := a.fetchSource(ctx, root, azureFilesSource()); err != nil {
		return nil, fmt.Errorf("fetching Azure Files CSI: %w", err)
	}
	var manifests [][]byte
	for _, name := range []string{"rbac-csi-azurefile-controller", "csi-azurefile-driver", "csi-azurefile-controller", "csi-azurefile-node"} {
		data, err := os.ReadFile(filepath.Join(root, "deploy", azureFilesTag, name+".yaml"))
		if err != nil {
			return nil, err
		}
		manifests = append(manifests, data)
	}
	return bytes.Join(manifests, []byte("\n---\n")), nil
}

func azureFilesSidecarTags(manifests []byte) ([]string, error) {
	tags := map[string]string{}
	err := inspectYAML(manifests, func(doc object) error {
		if doc["kind"] != "Deployment" && doc["kind"] != "DaemonSet" {
			return nil
		}
		pod, err := nested(doc, "spec", "template", "spec")
		if err != nil {
			return err
		}
		for _, field := range []string{"containers", "initContainers"} {
			containers, _ := pod[field].([]any)
			for _, item := range containers {
				container, _ := item.(object)
				ref, _ := container["image"].(string)
				image, tag, _ := strings.Cut(ref, ":")
				if image == azureFilesImageSource+"/"+azureFilesImage().Name {
					continue
				}
				if !strings.HasPrefix(image, azureFilesImageSource+"/") || !releasePattern.MatchString(tag) {
					return fmt.Errorf("unexpected Azure Files sidecar image %q", ref)
				}
				if prior := tags[image]; prior != "" && prior != ref {
					return fmt.Errorf("conflicting Azure Files sidecar tags: %s and %s", prior, ref)
				}
				tags[image] = ref
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, name := range azureFilesSidecarNames {
		ref := tags[azureFilesImageSource+"/"+name]
		if ref == "" {
			return nil, fmt.Errorf("missing %s in pinned Azure Files manifests", name)
		}
		refs = append(refs, ref)
	}
	if len(tags) != len(refs) {
		return nil, fmt.Errorf("unexpected sidecar in pinned Azure Files manifests")
	}
	return refs, nil
}

func (a App) resolveAzureFilesSidecars(ctx context.Context, root string) (map[string]string, error) {
	manifests, err := a.azureFilesManifests(ctx)
	if err != nil {
		return nil, err
	}
	refs, err := azureFilesSidecarTags(manifests)
	if err != nil {
		return nil, err
	}
	args := append([]string{"go", "run", "./cmd/ate-setup", "publish", "resolve-sidecars"}, refs...)
	data, err := a.Runner.Run(ctx, Command{
		Dir: root, Env: []string{"NO_DEV_ENV=1"},
		Args: append(args, "--no-dev-env", "--no-report-defaults"),
	})
	if err != nil {
		return nil, err
	}
	var pins map[string]string
	if err := json.Unmarshal(data, &pins); err != nil {
		return nil, fmt.Errorf("reading Azure Files sidecar digests: %w", err)
	}
	if err := validateAzureFilesSidecars(pins); err != nil {
		return nil, err
	}
	return pins, nil
}

func (a App) prepareAzureFiles(ctx context.Context, stage string, i Infrastructure) error {
	a.progress("Preparing Azure Files CSI %s manifests for Substrate and Kubernetes PVCs", azureFilesTag)
	manifests, err := a.azureFilesManifests(ctx)
	if err != nil {
		return err
	}
	data, err := renderAzureFiles(manifests, a.Config, i)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stage, azureFilesManifest), data, 0600)
}

func renderAzureFiles(manifests []byte, c Config, i Infrastructure) ([]byte, error) {
	if err := validateAzureFilesSidecars(c.Substrate.Images.AzureFilesSidecars); err != nil {
		return nil, err
	}
	image := azureFilesImage()
	if i.AzureFiles.UseDataPlaneAPI {
		if err := c.ValidateInstall(); err != nil {
			return nil, err
		}
		if !c.Substrate.AzureFilesUseDataPlaneAPI {
			return nil, fmt.Errorf("Azure Files data-plane provisioning requires the pinned OAuth controller")
		}
	}
	return deploy.Render(manifests, deploy.Values{
		Component: "azure-files",
		AzureFiles: deploy.AzureFilesValues{
			UseDataPlaneAPI: i.AzureFiles.UseDataPlaneAPI,
			ControllerImage: c.Substrate.Images.AzureFilesController,
			Sidecars:        c.Substrate.Images.AzureFilesSidecars,
			Subscription:    c.Azure.SubscriptionID, Tenant: i.TenantID, Group: i.ResourceGroup, Location: c.Azure.Location,
			Account: i.AzureFiles.StorageAccount, ControllerID: i.AzureFiles.ControllerClientID,
			Image: c.Substrate.Images.Repository + "/" + image.Name, Digest: image.Digest,
		},
	})
}

func (a App) installAzureFiles(ctx context.Context, root string) error {
	data, err := os.ReadFile(filepath.Join(root, azureFilesManifest))
	if err != nil {
		return err
	}
	a.progress("Installing Azure Files CSI and waiting for kubelet registration")
	if _, err := a.kubectl(ctx, data, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("applying Azure Files CSI: %w", err)
	}
	for _, args := range [][]string{
		{"rollout", "status", "deployment/csi-azurefile-controller", "-n", "kube-system", "--timeout=5m"},
		{"rollout", "status", "daemonset/csi-azurefile-node", "-n", "kube-system", "--timeout=5m"},
		{"wait", `--for=jsonpath={.spec.drivers[?(@.name=="file.csi.azure.com")].name}`, "csinode", "--all", "--timeout=5m"},
	} {
		if _, err := a.kubectl(ctx, nil, args...); err != nil {
			return fmt.Errorf("installing Azure Files CSI: %w", err)
		}
	}
	return nil
}
