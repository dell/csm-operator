//  Copyright © 2021-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//       http://www.apache.org/licenses/LICENSE-2.0
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

package operatorutils

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/logger"
	"github.com/dell/csm-operator/pkg/version"
	goYAML "gopkg.in/yaml.v3"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	admissionregistration "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	k8serror "k8s.io/apimachinery/pkg/api/errors"
	k8smeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	t1 "k8s.io/apimachinery/pkg/types"
	confv1 "k8s.io/client-go/applyconfigurations/apps/v1"
	acorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	k8sClient "github.com/dell/csm-operator/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// wrapper for UT to allow more coverage when testing
var yamlUnmarshal = func(data []byte, v interface{}) error {
	return yaml.Unmarshal(data, v)
}

// K8sImagesConfig -
type K8sImagesConfig struct {
	K8sVersion string `json:"kubeversion" yaml:"kubeversion"`
	Images     struct {
		Attacher              string `json:"attacher" yaml:"attacher"`
		Provisioner           string `json:"provisioner" yaml:"provisioner"`
		Snapshotter           string `json:"snapshotter" yaml:"snapshotter"`
		Registrar             string `json:"registrar" yaml:"registrar"`
		Resizer               string `json:"resizer" yaml:"resizer"`
		Externalhealthmonitor string `json:"externalhealthmonitorcontroller" yaml:"externalhealthmonitorcontroller"`
		Metadataretriever     string `json:"metadataretriever" yaml:"metadataretriever"`
		Sdc                   string `json:"sdc" yaml:"sdc"`
		Sdcmonitor            string `json:"sdcmonitor" yaml:"sdcmonitor"`
		Podmon                string `json:"podmon" yaml:"podmon"`
		CSIRevProxy           string `json:"csiReverseProxy" yaml:"csiReverseProxy"`
	} `json:"images" yaml:"images"`
}

// SidecarImagesConfig is the consolidated sidecar image version matrix read
// from driverconfig/common/sidecar-images.yaml. It holds one default image
// set plus sparse per-k8s-minor-version overrides, replacing the former
// default.yaml + one k8s-<major.minor>-values.yaml file per version.
type SidecarImagesConfig struct {
	Default   K8sImagesConfig            `json:"default" yaml:"default"`
	Overrides map[string]K8sImagesConfig `json:"overrides" yaml:"overrides"`
}

// ResolveK8sImages merges the default image set with the override (if any)
// registered for k8sVersion (e.g. "1.34"). Only non-empty override fields
// replace the corresponding default field, so an override only needs to
// specify the images that actually differ from the default.
func (s SidecarImagesConfig) ResolveK8sImages(k8sVersion string) K8sImagesConfig {
	result := s.Default
	override, ok := s.Overrides[k8sVersion]
	if !ok {
		return result
	}
	merge := func(dst *string, src string) {
		if src != "" {
			*dst = src
		}
	}
	merge(&result.Images.Attacher, override.Images.Attacher)
	merge(&result.Images.Provisioner, override.Images.Provisioner)
	merge(&result.Images.Snapshotter, override.Images.Snapshotter)
	merge(&result.Images.Registrar, override.Images.Registrar)
	merge(&result.Images.Resizer, override.Images.Resizer)
	merge(&result.Images.Externalhealthmonitor, override.Images.Externalhealthmonitor)
	merge(&result.Images.Metadataretriever, override.Images.Metadataretriever)
	merge(&result.Images.Sdc, override.Images.Sdc)
	merge(&result.Images.Sdcmonitor, override.Images.Sdcmonitor)
	merge(&result.Images.Podmon, override.Images.Podmon)
	merge(&result.Images.CSIRevProxy, override.Images.CSIRevProxy)
	return result
}

// OperatorConfig -
type OperatorConfig struct {
	IsOpenShift     bool
	K8sVersion      K8sImagesConfig
	ConfigDirectory string
}

// RbacYAML -
type RbacYAML struct {
	ServiceAccount     corev1.ServiceAccount
	ClusterRole        rbacv1.ClusterRole
	ClusterRoleBinding rbacv1.ClusterRoleBinding
	Role               rbacv1.Role
	RoleBinding        rbacv1.RoleBinding
}

// ControllerYAML -
type ControllerYAML struct {
	Deployment confv1.DeploymentApplyConfiguration
	Rbac       RbacYAML
}

// StatefulControllerYAML -
type StatefulControllerYAML struct {
	StatefulSet confv1.StatefulSetApplyConfiguration
	Rbac        RbacYAML
}

// NodeYAML -
type NodeYAML struct {
	DaemonSetApplyConfig confv1.DaemonSetApplyConfiguration
	Rbac                 RbacYAML
}

// ClusterConfig -
type ClusterConfig struct {
	ClusterID         string
	ClusterCTRLClient crclient.Client
	ClusterK8sClient  kubernetes.Interface
}

// CSMComponentType - type constraint for DriverType and ModuleType
type CSMComponentType interface {
	csmv1.ModuleType | csmv1.DriverType
}

// LatestVersion - used in minimal manifests for CSM
type LatestVersion struct {
	Version string `yaml:"version"`
}

// VersionSpec defines the version of the driver and its images
type VersionSpec struct {
	Version string            `yaml:"version"`
	Images  map[string]string `yaml:",inline"`
}

const (
	// DefaultReleaseName constant
	DefaultReleaseName = "<DriverDefaultReleaseName>"
	// DefaultReleaseNamespace constant
	DefaultReleaseNamespace = "<DriverDefaultReleaseNamespace>"
	// DefaultImagePullPolicy constant
	DefaultImagePullPolicy = "IfNotPresent"
	// KubeletConfigDir path
	KubeletConfigDir = "<KUBELET_CONFIG_DIR>"
	// ReplicationControllerNameSpace -
	ReplicationControllerNameSpace = "dell-replication-controller"
	// ReplicationControllerManager -
	ReplicationControllerManager = "dell-replication-controller-manager"
	// ReplicationControllerInit -
	ReplicationControllerInit = "dell-replication-controller-init"
	// ReplicationSideCarName -
	ReplicationSideCarName = "dell-csi-replicator"
	// ResiliencySideCarName -
	ResiliencySideCarName = "podmon"
	// DefaultSourceClusterID -
	DefaultSourceClusterID = "default-source-cluster"
	// AuthorizationNamespace - authorization
	AuthorizationNamespace = "authorization"
	// PodmonControllerComponent - podmon-controller
	PodmonControllerComponent = "podmon-controller"
	// PodmonNodeComponent - podmon-node
	PodmonNodeComponent = "podmon-node"
	// ExistingNamespace - existing namespace
	ExistingNamespace = "<ExistingNameSpace>"
	// ClientNamespace - client namespace
	ClientNamespace = "<ClientNameSpace>"
	// BrownfieldManifest - brownfield-onboard.yaml
	BrownfieldManifest = "brownfield-onboard.yaml"
	// DefaultKubeletConfigDir - default kubelet config directory
	DefaultKubeletConfigDir = "/var/lib/kubelet"
	// ObservabilityNamespace - karavi
	ObservabilityNamespace = "karavi"
	// configmap
	CSMImages = "csm-images"
)

// SplitYaml divides a big bytes of yaml files in individual yaml files.
func SplitYaml(gaintYAML []byte) ([][]byte, error) {
	decoder := goYAML.NewDecoder(bytes.NewReader(gaintYAML))
	nullByte := []byte{110, 117, 108, 108, 10} // byte returned by  goYAML when yaml is empty

	var res [][]byte
	for {
		var value interface{}
		if err := decoder.Decode(&value); err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		valueBytes, err := goYAML.Marshal(value)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(valueBytes, nullByte) {
			res = append(res, valueBytes)
		}
	}
	return res, nil
}

// UpdateSideCarApply -
func UpdateSideCarApply(ctx context.Context, sideCars []csmv1.ContainerTemplate, c *acorev1.ContainerApplyConfiguration, cr csmv1.ContainerStorageModule, matched VersionSpec) {
	UpdateContainerApply(ctx, sideCars, c, cr, matched)
}

func UpdateContainerApply(ctx context.Context, toBeApplied []csmv1.ContainerTemplate, c *acorev1.ContainerApplyConfiguration, cr csmv1.ContainerStorageModule, matched VersionSpec) {
	sidecarInSpec := false
	// Apples to sidecars referenced in the spec
	for _, ctr := range toBeApplied {
		if *c.Name == ctr.Name {
			sidecarInSpec = true

			imageResolved := false
			if matched.Version != "" {
				if img := matched.Images[ctr.Name]; img != "" {
					*c.Image = img
					imageResolved = true
				}
			}
			if !imageResolved {
				if cr.Spec.CustomRegistry != "" {
					*c.Image = ResolveImage(ctx, string(*c.Image), cr)
				} else if ctr.Image != "" {
					*c.Image = string(ctr.Image)
				}
			}

			if ctr.ImagePullPolicy != "" {
				if c.ImagePullPolicy != nil {
					*c.ImagePullPolicy = ctr.ImagePullPolicy
				} else {
					c.ImagePullPolicy = &ctr.ImagePullPolicy
				}
			}
			emptyEnv := make([]corev1.EnvVar, 0)
			c.Env = ReplaceAllApplyCustomEnvs(c.Env, emptyEnv, ctr.Envs)
			c.Args = ReplaceAllArgs(c.Args, ctr.Args)
		}
	}

	// Update all other csi sidecar images that are not referenced in cr.Spec.Driver.SideCars
	if !sidecarInSpec {
		if matched.Version != "" {
			if img := matched.Images[*c.Name]; img != "" {
				*c.Image = img
				return
			}
		}
		if cr.Spec.CustomRegistry != "" {
			*c.Image = ResolveImage(ctx, string(*c.Image), cr)
		}
	}
}

// UseOperatorSidecarImages reports whether the operator-wide sidecar image set
// (driverconfig/common/sidecar-images.yaml) should replace the sidecar images
// pinned in the versioned driver templates.
//
// The operator-wide set always tracks the newest release. Applying it to a CR
// that still targets an older driver config version would roll that CR's pods
// to newer sidecars merely because the operator binary was upgraded, before
// spec.version was changed. For such CRs the sidecar images pinned in the
// versioned template are kept. Whenever the driver config version or the
// release data cannot be resolved, the operator-wide set is applied.
func UseOperatorSidecarImages(driverType, driverConfigVersion string, op OperatorConfig) bool {
	if driverType == string(csmv1.PowerScale) {
		driverType = string(csmv1.PowerScaleName)
	}
	if driverType == "" || driverConfigVersion == "" {
		return true
	}
	info, err := version.Load(filepath.Join(op.ConfigDirectory, "common", "csm-releases.yaml"))
	if err != nil {
		return true
	}
	latest, err := version.ParseSemver(info.ConfigVersionAtIndex(driverType, 0))
	if err != nil {
		return true
	}
	current, err := version.ParseSemver(driverConfigVersion)
	if err != nil {
		return true
	}
	if current.Major != latest.Major {
		return current.Major > latest.Major
	}
	if current.Minor != latest.Minor {
		return current.Minor > latest.Minor
	}
	return current.Patch >= latest.Patch
}

// ReplaceAllContainerImageApply -
func ReplaceAllContainerImageApply(img K8sImagesConfig, c *acorev1.ContainerApplyConfiguration) {
	switch *c.Name {
	case csmv1.Provisioner:
		*c.Image = img.Images.Provisioner
	case csmv1.Attacher:
		*c.Image = img.Images.Attacher
	case csmv1.Snapshotter:
		*c.Image = img.Images.Snapshotter
	case csmv1.Registrar:
		*c.Image = img.Images.Registrar
	case csmv1.Resizer:
		*c.Image = img.Images.Resizer
	case csmv1.Externalhealthmonitor:
		*c.Image = img.Images.Externalhealthmonitor
	case csmv1.Sdc:
		*c.Image = img.Images.Sdcmonitor // driverconfig-default.yaml has only sdcmonitor entry which points to sdc image.
	case csmv1.Sdcmonitor:
		*c.Image = img.Images.Sdcmonitor
	case string(csmv1.Resiliency):
		*c.Image = img.Images.Podmon
	}
}

// UpdateInitContainerApply -
func UpdateInitContainerApply(ctx context.Context, initContainers []csmv1.ContainerTemplate, c *acorev1.ContainerApplyConfiguration, cr csmv1.ContainerStorageModule, matched VersionSpec) {
	UpdateContainerApply(ctx, initContainers, c, cr, matched)
}

// ReplaceAllApplyCustomEnvs -
func ReplaceAllApplyCustomEnvs(driverEnv []acorev1.EnvVarApplyConfiguration,
	commonEnv []corev1.EnvVar,
	nrEnv []corev1.EnvVar,
) []acorev1.EnvVarApplyConfiguration {
	newEnv := make([]acorev1.EnvVarApplyConfiguration, 0)
	temp := make(map[string]string)

	// get the name and value of the new env and store it in a map using name as key
	for _, update := range commonEnv {
		if update.Value == "" {
			update.Value = "NA"
		}
		temp[update.Name] = update.Value
	}
	for _, update := range nrEnv {
		if update.Value == "" {
			update.Value = "NA"
		}
		temp[update.Name] = update.Value
	}
	for _, old := range driverEnv {
		// Update the value for an existing name
		if temp[*old.Name] != "" {
			val := temp[*old.Name]
			if val == "NA" {
				val = ""
			}
			e := acorev1.EnvVarApplyConfiguration{
				Name:  old.Name,
				Value: &val,
			}
			newEnv = append(newEnv, e)
		} else {
			// if new config does not have a value for the existing name...
			e := acorev1.EnvVarApplyConfiguration{
				Name: old.Name,
			}
			if old.ValueFrom != nil {
				pRef := old.ValueFrom.FieldRef
				if pRef != nil {
					path := *pRef.FieldPath
					e = acorev1.EnvVarApplyConfiguration{
						Name: old.Name,
						ValueFrom: &acorev1.EnvVarSourceApplyConfiguration{
							FieldRef: &acorev1.ObjectFieldSelectorApplyConfiguration{
								FieldPath: &path,
							},
						},
					}
				}
				sRef := old.ValueFrom.SecretKeyRef
				if sRef != nil {
					secret := &acorev1.SecretKeySelectorApplyConfiguration{
						Key:      sRef.Key,
						Optional: sRef.Optional,
					}
					secret.WithName(*sRef.Name)
					e = acorev1.EnvVarApplyConfiguration{
						Name: old.Name,
						ValueFrom: &acorev1.EnvVarSourceApplyConfiguration{
							SecretKeyRef: secret,
						},
					}
				}
			} else {
				e = acorev1.EnvVarApplyConfiguration{
					Name:  old.Name,
					Value: old.Value,
				}
			}

			newEnv = append(newEnv, e)
		}
	}
	return newEnv
}

// dangerousArgKeys is a denylist of container flag names that can load shared
// objects, remote bundles, or alternate configuration — primitives that turn an
// otherwise-benign operator-managed image into a file-write / plugin-load /
// remote-fetch engine. None of these are legitimately supplied by a user through a
// CR container's args, so CR-supplied occurrences are dropped before the merge.
// The trusted template defaults are never filtered.
//
// Names are stored normalized (see normalizeFlagName): without leading dashes, so one
// entry covers "-x", "--x" and "-x=v"/"--x=v"; lowercase for multi-character names.
//
// DEFENSE IN DEPTH, NOT A SECURITY BOUNDARY. A denylist cannot be complete: alternate flag
// names and program-specific spellings are not covered. The primary controls
// are the authorization-boundary ValidatingAdmissionPolicy and the image allowlist; a
// per-container permitted-flag allow-list is the complete fix and is tracked as a follow-up.
//
// The filter runs for every container whose CR args are merged by ReplaceAllArgs: driver
// sidecars and init containers, the authorization sidecar, and resiliency podmon. It is
// deliberately global rather than scoped to OPA, Redis or nginx containers: the image allowlist
// matches registries, not container names, so any of these containers can be re-imaged to an
// OPA, Redis, nginx or OpenTelemetry collector image, and a container's name says nothing about
// the image it runs. None of the shipped sidecar images defines these flags.
var dangerousArgKeys = map[string]struct{}{
	"loadmodule":  {}, // redis: load an arbitrary shared object (code exec)
	"bundle":      {}, // opa: load policy bundle from an arbitrary source
	"b":           {}, // opa: short form of --bundle
	"set":         {}, // opa: inject config (services/plugins/remote URLs)
	"c":           {}, // opa/nginx/redis: load an alternate config file/URL
	"config-file": {}, // load an alternate config file
	"g":           {}, // nginx: inject global directives (e.g. load_module)
	"config":      {}, // otel-collector: --config loads file: and https: locations
	"set-file":    {}, // opa: override config values from a file (same class as config-file)
}

// longFlagShape matches a single-dash LONG flag as Go's flag package and klog accept it
// ("-csi-address", "-kube-api-qps"): letters, digits, '_' and '-'. Such a token is never
// mistaken for an attached short value.
var longFlagShape = regexp.MustCompile(`^-[A-Za-z0-9][A-Za-z0-9_-]*$`)

// isAttachedShortFlag reports whether key is a single-dash token that starts with a denylisted
// single-letter flag and carries its value attached ("-c/etc/x", "-bhttp://x", "-gpid /tmp/x;").
// normalizeFlagName keeps such a token whole as the name, so it never matches the bare letter
// in dangerousArgKeys, yet programs such as OPA and nginx accept the attached form. Tokens
// shaped like a long flag (longFlagShape) are left alone so legitimate single-dash flags such
// as "-csi-address" are not dropped. Residual gap: a letters-only attached value ("-cfoo") has
// the same shape as a long flag and is not detected.
func isAttachedShortFlag(key string) bool {
	if len(key) < 3 || key[0] != '-' || key[1] == '-' {
		return false
	}
	if _, bad := dangerousArgKeys[key[1:2]]; !bad {
		return false
	}
	return !longFlagShape.MatchString(key)
}

// argKey returns the flag key of a container arg: the token before the first
// '=' (e.g. "--feature-gates=X=true" -> "--feature-gates"). Args without '='
// are their own key.
func argKey(arg string) string {
	return strings.SplitN(arg, "=", 2)[0]
}

// normalizeFlagName returns the comparable name of a flag key for denylist lookup:
// leading dashes removed, and lowercased when it has more than one character. Single
// letters keep their case because "-C" and "-c" are different flags in many CLIs.
// ok is false when key is not a flag (no leading dash) or has no name, so a bare
// positional token such as "c" is never mistaken for the "-c" flag.
func normalizeFlagName(key string) (name string, ok bool) {
	if !strings.HasPrefix(key, "-") {
		return "", false
	}
	name = strings.TrimLeft(key, "-")
	if name == "" {
		return "", false
	}
	if len(name) > 1 {
		name = strings.ToLower(name)
	}
	return name, true
}

// filterDangerousArgs drops CR-supplied args whose flag name is on the
// dangerousArgKeys denylist, logging each dropped arg as a warning.
//
// Three spellings are handled. An attached short value ("-c/path") is one token and is dropped
// whole. "--key=value" is one token and is dropped whole. For
// "--key value" the flag and its value are separate tokens: the flag is dropped, and so
// is the following token unless it starts with "-" (then it is a flag of its own and is
// evaluated on its own). Otherwise the value would be left behind as a bare argument.
func filterDangerousArgs(crArgs []string) []string {
	kept := make([]string, 0, len(crArgs))
	for i := 0; i < len(crArgs); i++ {
		arg := crArgs[i]
		key := argKey(arg)
		name, isFlag := normalizeFlagName(key)
		_, denied := dangerousArgKeys[name]
		attached := isFlag && !denied && isAttachedShortFlag(key)
		if !isFlag || !(denied || attached) {
			kept = append(kept, arg)
			continue
		}
		log := logger.GetLogger(context.Background())
		log.Warnw("dropping disallowed container arg from CR", "arg", arg)
		// an attached value is part of the token itself, so there is no separate value to drop
		if !attached && key == arg && i+1 < len(crArgs) && !strings.HasPrefix(crArgs[i+1], "-") {
			log.Warnw("dropping value of disallowed container arg from CR", "arg", arg, "value", crArgs[i+1])
			i++
		}
	}
	return kept
}

// ReplaceAllArgs merges user-supplied CR container args (crArgs) into a
// container's trusted template default args (defaultArgs).
//
// A CR arg whose flag key already exists in defaultArgs overrides that default
// in place (value re-tuning, e.g. --feature-gates or --monitor-interval); a CR
// arg with a new key is appended. Matching is by exact flag key (the token
// before '='), not a loose substring, so a key like "--v" no longer collides
// with unrelated flags such as "--volume-name".
// Flag-injection primitives on the dangerousArgKeys denylist (defense in depth, see its
// documentation) are dropped first, together with their space-separated value.
func ReplaceAllArgs(defaultArgs, crArgs []string) []string {
	crArgs = filterDangerousArgs(crArgs)
	merge := []string{}
	for _, crArg := range crArgs {
		found := false
		keyNew := argKey(crArg)
		for i, def := range defaultArgs {
			if argKey(def) == keyNew {
				defaultArgs[i] = crArg
				found = true
			}
		}
		if !found {
			merge = append(merge, crArg)
		}
	}

	defaultArgs = append(defaultArgs, merge...)
	return defaultArgs
}

// ModifyCommonCR -
func ModifyCommonCR(YamlString string, cr csmv1.ContainerStorageModule) string {
	if cr.Name != "" {
		YamlString = strings.ReplaceAll(YamlString, DefaultReleaseName, cr.Name)
	}
	if cr.Namespace != "" {
		YamlString = strings.ReplaceAll(YamlString, DefaultReleaseNamespace, cr.Namespace)
	}
	path := DefaultKubeletConfigDir
	if cr.Spec.Driver.Common != nil {
		if string(cr.Spec.Driver.Common.ImagePullPolicy) != "" {
			YamlString = strings.ReplaceAll(YamlString, DefaultImagePullPolicy, string(cr.Spec.Driver.Common.ImagePullPolicy))
		}
		for _, env := range cr.Spec.Driver.Common.Envs {
			if env.Name == "KUBELET_CONFIG_DIR" {
				path = env.Value
				break
			}
		}
	}
	YamlString = strings.ReplaceAll(YamlString, KubeletConfigDir, path)
	return YamlString
}

// GetCTRLObject - get controller object
func GetCTRLObject(CtrlBuf []byte) ([]crclient.Object, error) {
	ctrlObjects := []crclient.Object{}

	bufs, err := SplitYaml(CtrlBuf)
	if err != nil {
		return ctrlObjects, err
	}

	for _, raw := range bufs {
		var meta metav1.TypeMeta
		err = yamlUnmarshal(raw, &meta)
		if err != nil {
			return ctrlObjects, err
		}
		switch meta.Kind {
		case "ServiceAccount":
			var sa corev1.ServiceAccount
			if err := yamlUnmarshal(raw, &sa); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &sa)

		case "ClusterRole":
			var cr rbacv1.ClusterRole
			if err := yamlUnmarshal(raw, &cr); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &cr)

		case "ClusterRoleBinding":
			var crb rbacv1.ClusterRoleBinding
			if err := yamlUnmarshal(raw, &crb); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &crb)

		case "Service":

			var sv corev1.Service
			if err := yamlUnmarshal(raw, &sv); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &sv)

		case "ConfigMap":

			var cm corev1.ConfigMap
			if err := yamlUnmarshal(raw, &cm); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &cm)

		case "Deployment":

			var dp appsv1.Deployment
			if err := yamlUnmarshal(raw, &dp); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &dp)

		}
	}

	return ctrlObjects, nil
}

// GetModuleComponentObj - get module component object from config yaml string
func GetModuleComponentObj(CtrlBuf []byte) ([]crclient.Object, error) {
	ctrlObjects := []crclient.Object{}

	bufs, err := SplitYaml(CtrlBuf)
	if err != nil {
		return ctrlObjects, err
	}

	for _, raw := range bufs {
		var meta metav1.TypeMeta
		err = yamlUnmarshal(raw, &meta)
		if err != nil {
			return ctrlObjects, err
		}
		switch meta.Kind {

		case "CustomResourceDefinition":
			var crd apiextv1.CustomResourceDefinition
			err := yamlUnmarshal(raw, &crd)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &crd)

		case "ServiceAccount":
			var sa corev1.ServiceAccount
			err := yamlUnmarshal(raw, &sa)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &sa)

		case "ClusterRole":
			var cr rbacv1.ClusterRole
			if err := yamlUnmarshal(raw, &cr); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &cr)

		case "ClusterRoleBinding":
			var crb rbacv1.ClusterRoleBinding
			if err := yamlUnmarshal(raw, &crb); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &crb)

		case "Role":
			var r rbacv1.Role
			if err := yamlUnmarshal(raw, &r); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &r)

		case "RoleBinding":
			var rb rbacv1.RoleBinding
			if err := yamlUnmarshal(raw, &rb); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &rb)

		case "Service":

			var sv corev1.Service
			if err := yamlUnmarshal(raw, &sv); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &sv)

		case "PersistentVolumeClaim":
			var pvc corev1.PersistentVolumeClaim
			err := yamlUnmarshal(raw, &pvc)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &pvc)

		case "Job":
			var j batchv1.Job
			err := yamlUnmarshal(raw, &j)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &j)

		case "IngressClass":
			var ic networking.IngressClass
			err := yamlUnmarshal(raw, &ic)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &ic)

		case "Ingress":
			var i networking.Ingress
			err := yamlUnmarshal(raw, &i)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &i)

		case "NetworkPolicy":
			var np networking.NetworkPolicy
			err := yamlUnmarshal(raw, &np)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &np)

		case "ValidatingWebhookConfiguration":
			var vwc admissionregistration.ValidatingWebhookConfiguration
			err := yamlUnmarshal(raw, &vwc)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &vwc)

		case "MutatingWebhookConfiguration":
			var mwc admissionregistration.MutatingWebhookConfiguration
			err := yamlUnmarshal(raw, &mwc)
			if err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &mwc)

		case "ConfigMap":
			var cm corev1.ConfigMap
			if err := yamlUnmarshal(raw, &cm); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &cm)

		case "Secret":
			var s corev1.Secret
			if err := yamlUnmarshal(raw, &s); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &s)

		case "Deployment":
			var dp appsv1.Deployment
			if err := yamlUnmarshal(raw, &dp); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &dp)

		case "DaemonSet":
			var ds appsv1.DaemonSet
			if err := yamlUnmarshal(raw, &ds); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &ds)

		case "Issuer":
			var is certmanagerv1.Issuer
			if err := yamlUnmarshal(raw, &is); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &is)

		case "Certificate":
			var ct certmanagerv1.Certificate
			if err := yamlUnmarshal(raw, &ct); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &ct)

		case "StatefulSet":
			var ss appsv1.StatefulSet
			if err := yamlUnmarshal(raw, &ss); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &ss)

		case "StorageClass":
			var sc storagev1.StorageClass
			if err := yamlUnmarshal(raw, &sc); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &sc)

		case "PersistentVolume":
			var pv corev1.PersistentVolume
			if err := yamlUnmarshal(raw, &pv); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &pv)

		case "Namespace":
			var ss corev1.Namespace
			if err := yamlUnmarshal(raw, &ss); err != nil {
				return ctrlObjects, err
			}

			ctrlObjects = append(ctrlObjects, &ss)

		case "GatewayClass":
			var gc gatewayv1.GatewayClass
			if err := yamlUnmarshal(raw, &gc); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &gc)

		case "Gateway":
			var gw gatewayv1.Gateway
			if err := yamlUnmarshal(raw, &gw); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &gw)

		case "HTTPRoute":
			var hr gatewayv1.HTTPRoute
			if err := yamlUnmarshal(raw, &hr); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &hr)

		case "NginxGateway", "NginxProxy", "ServiceMonitor":
			var obj unstructured.Unstructured
			if err := yamlUnmarshal(raw, &obj.Object); err != nil {
				return ctrlObjects, err
			}
			ctrlObjects = append(ctrlObjects, &obj)
		}

	}

	return ctrlObjects, nil
}

// GetDriverYaml -
func GetDriverYaml(YamlString, kind string) (interface{}, error) {
	bufs, err := SplitYaml([]byte(YamlString))
	if err != nil {
		return nil, err
	}
	rbac := RbacYAML{}
	var podBuf []byte
	for _, raw := range bufs {
		var meta metav1.TypeMeta
		err = yamlUnmarshal(raw, &meta)
		if err != nil {
			return nil, err
		}
		switch meta.Kind {
		case kind:
			podBuf = raw
		case "ServiceAccount":
			var sa corev1.ServiceAccount
			err := yamlUnmarshal(raw, &sa)
			if err != nil {
				return nil, err
			}
			rbac.ServiceAccount = sa
		case "ClusterRole":
			var cr rbacv1.ClusterRole
			err := yamlUnmarshal(raw, &cr)
			if err != nil {
				return nil, err
			}
			rbac.ClusterRole = cr

		case "ClusterRoleBinding":
			var crb rbacv1.ClusterRoleBinding
			err := yamlUnmarshal(raw, &crb)
			if err != nil {
				return nil, err
			}
			rbac.ClusterRoleBinding = crb

		case "Role":
			var crole rbacv1.Role
			err := yamlUnmarshal(raw, &crole)
			if err != nil {
				return nil, err
			}
			rbac.Role = crole

		case "RoleBinding":
			var rb rbacv1.RoleBinding
			err := yamlUnmarshal(raw, &rb)
			if err != nil {
				return nil, err
			}
			rbac.RoleBinding = rb

		}
	}

	if kind == "Deployment" {
		var dp confv1.DeploymentApplyConfiguration
		err := yamlUnmarshal(podBuf, &dp)
		if err != nil {
			return nil, err
		}
		return ControllerYAML{
			Deployment: dp,
			Rbac:       rbac,
		}, nil
	} else if kind == "DaemonSet" {
		var dsac confv1.DaemonSetApplyConfiguration

		err := yamlUnmarshal(podBuf, &dsac)
		if err != nil {
			return nil, err
		}
		return NodeYAML{
			DaemonSetApplyConfig: dsac,
			Rbac:                 rbac,
		}, nil
	}

	return nil, fmt.Errorf("unsupported kind %s", kind)
}

// DeleteObject -
func DeleteObject(ctx context.Context, obj crclient.Object, ctrlClient crclient.Client) error {
	log := logger.GetLogger(ctx)

	kind := obj.GetObjectKind().GroupVersionKind().Kind
	name := obj.GetName()

	err := ctrlClient.Get(ctx, t1.NamespacedName{Name: name, Namespace: obj.GetNamespace()}, obj)

	if err != nil && k8serror.IsNotFound(err) {
		log.Infow("Object not found to delete", "Name:", name, "Kind:", kind, "Namespace:", obj.GetNamespace())
		return nil
	} else if err != nil && k8smeta.IsNoMatchError(err) {
		log.Infow("CRD not found for object, skipping deletion", "Name:", name, "Kind:", kind, "Namespace:", obj.GetNamespace())
		return nil
	} else if err != nil {
		log.Errorw("error to find object in deleteObj", "Error", err.Error(), "Name:", name, "Kind:", kind)
		return err
	}

	log.Infow("Deleting object", "Name:", name, "Kind:", kind)
	err = ctrlClient.Delete(ctx, obj, client.PropagationPolicy(metav1.DeletePropagationBackground))
	if err != nil && !k8serror.IsNotFound(err) {
		return err
	}
	return nil
}

// ApplyObject -
func ApplyObject(ctx context.Context, obj crclient.Object, ctrlClient crclient.Client) error {
	log := logger.GetLogger(ctx)

	kind := obj.GetObjectKind().GroupVersionKind().Kind
	name := obj.GetName()

	k8sObj := obj.DeepCopyObject().(crclient.Object)
	err := ctrlClient.Get(ctx, t1.NamespacedName{Name: name, Namespace: obj.GetNamespace()}, k8sObj)

	if err != nil && k8serror.IsNotFound(err) {
		log.Infow("Creating a new Object", "Name:", name, "Kind:", kind)
		err = ctrlClient.Create(ctx, obj)
		if err != nil && k8smeta.IsNoMatchError(err) {
			// CRD not found, skip this object
			log.Warnw("CRD not found for object, skipping creation", "Name:", name, "Kind:", kind, "Error", err.Error())
			return nil
		}
		if err != nil {
			return err
		}

	} else if err != nil && k8smeta.IsNoMatchError(err) {
		// CRD not found, skip this object
		log.Warnw("CRD not found for object, skipping", "Name:", name, "Kind:", kind, "Error", err.Error())
		return nil
	} else if err != nil {
		log.Errorw("Unknown error.", "Error", err.Error())
		return err
	} else {
		log.Infow("Updating a new Object", "Name:", name, "Kind:", kind)
		// Copy data/changes from obj to k8s object that already exists on the cluster
		// Preserve server-generated metadata (resourceVersion, UID) so the Update succeeds.
		existingResourceVersion := k8sObj.GetResourceVersion()
		existingUID := k8sObj.GetUID()
		merged, err := overlayOnExisting(k8sObj, obj)
		if err != nil {
			log.Errorw("Failed to overlay object on existing", "Name:", name, "Kind:", kind, "Error", err.Error())
			return fmt.Errorf("overlaying %s/%s on existing: %w", kind, name, err)
		}
		merged.SetResourceVersion(existingResourceVersion)
		merged.SetUID(existingUID)

		if unchangedFromExisting(k8sObj, merged) {
			log.Debugw("Object already up to date, skipping update", "Name:", name, "Kind:", kind)
			return nil
		}
		obj = merged

		if err = ctrlClient.Update(ctx, obj); err != nil {
			log.Errorw("Object update failed", "Name:", name, "Kind:", kind, "Error", err.Error())
			return err
		}
	}
	return nil
}

// unchangedFromExisting reports whether applying merged would leave the object
// as it already is on the cluster, so the Update can be skipped. Fields the API
// server owns (creation time, generation, managed fields, type metadata) are
// ignored. Objects the server defaults heavily, such as Deployments, usually
// still differ and are updated as before.
func unchangedFromExisting(existing, merged crclient.Object) bool {
	candidate, ok := merged.DeepCopyObject().(crclient.Object)
	if !ok {
		return false
	}
	candidate.GetObjectKind().SetGroupVersionKind(existing.GetObjectKind().GroupVersionKind())
	candidate.SetCreationTimestamp(existing.GetCreationTimestamp())
	candidate.SetGeneration(existing.GetGeneration())
	candidate.SetManagedFields(existing.GetManagedFields())
	return apiequality.Semantic.DeepEqual(existing, candidate)
}

// overlayOnExisting returns the desired object laid over the one already on the
// cluster, keeping fields the desired object does not mention (for example
// labels set by others) while letting the desired object win everywhere it does.
//
// Lists are replaced, not merged element by element. json.Unmarshal into a
// populated slice decodes each new element into the old element at the same
// index, so anything the new element omits survives from the old one. That is
// wrong whenever a list is reordered: an env list that gains an entry at the front
// leaves the old secret-backed REDIS_PASSWORD's valueFrom on the entry that now
// occupies its slot, and Kubernetes rejects an env var with both value and
// valueFrom. The result is decoded into a fresh object for the same reason.
func overlayOnExisting(existing, desired crclient.Object) (crclient.Object, error) {
	if existing == nil || desired == nil {
		return nil, errors.New("existing and desired objects must not be nil")
	}
	existingType := reflect.TypeOf(existing)
	if existingType.Kind() != reflect.Pointer {
		return nil, fmt.Errorf("existing object must be a pointer, got %T", existing)
	}

	existingMap, err := toJSONMap(existing)
	if err != nil {
		return nil, fmt.Errorf("marshaling existing object: %w", err)
	}
	desiredMap, err := toJSONMap(desired)
	if err != nil {
		return nil, fmt.Errorf("marshaling desired object: %w", err)
	}

	mergedJSON, err := json.Marshal(mergeReplacingLists(existingMap, desiredMap))
	if err != nil {
		return nil, fmt.Errorf("marshaling merged object: %w", err)
	}

	merged, ok := reflect.New(existingType.Elem()).Interface().(crclient.Object)
	if !ok {
		return nil, fmt.Errorf("type %T does not implement client.Object", existing)
	}
	if err := json.Unmarshal(mergedJSON, merged); err != nil {
		return nil, fmt.Errorf("unmarshaling merged JSON: %w", err)
	}
	return merged, nil
}

// toJSONMap converts an object to its generic JSON form. Numbers are kept exact
// rather than being rounded through float64.
func toJSONMap(obj crclient.Object) (map[string]interface{}, error) {
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	out := map[string]interface{}{}
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// mergeReplacingLists overlays src on dst the way a JSON merge patch (RFC 7386)
// does: objects are merged recursively and every other value, lists included,
// replaces what dst had.
//
// Map keys that src does not mention are kept, never deleted. A key dropped or
// renamed in a later release (a ConfigMap data key, a label, an annotation, a
// nodeSelector entry) therefore stays on the cluster object. Templates must not
// rely on an upgrade to remove map keys.
func mergeReplacingLists(dst, src map[string]interface{}) map[string]interface{} {
	for key, value := range src {
		if srcMap, ok := value.(map[string]interface{}); ok {
			if dstMap, ok := dst[key].(map[string]interface{}); ok {
				dst[key] = mergeReplacingLists(dstMap, srcMap)
				continue
			}
		}
		dst[key] = value
	}
	return dst
}

// ApplyCTRLObject -
// TODO: Refactor to make use of ApplyObject. There's no need for so much repeated code.
func ApplyCTRLObject(ctx context.Context, obj crclient.Object, ctrlClient crclient.Client) error {
	log := logger.GetLogger(ctx)

	tempObj := obj.DeepCopyObject().(crclient.Object)
	kind := tempObj.GetObjectKind().GroupVersionKind().Kind
	name := tempObj.GetName()

	err := ctrlClient.Get(ctx, t1.NamespacedName{Name: name, Namespace: tempObj.GetNamespace()}, tempObj)

	if err != nil && k8serror.IsNotFound(err) {
		log.Infow("Creating a new Object", "Name:", name, "Kind:", kind)
		err = ctrlClient.Create(ctx, obj)
		if err != nil && k8smeta.IsNoMatchError(err) {
			// CRD not found, skip this object
			log.Warnw("CRD not found for object, skipping creation", "Name:", name, "Kind:", kind, "Error", err.Error())
			return nil
		}
		if err != nil {
			return err
		}

	} else if err != nil && k8smeta.IsNoMatchError(err) {
		// CRD not found, skip this object
		log.Warnw("CRD not found for object, skipping", "Name:", name, "Kind:", kind, "Error", err.Error())
		return nil
	} else if err != nil {
		log.Errorw("Unknown error.", "Error", err.Error())
		return err
	} else {
		log.Infow("Updating a new Object", "Name:", name, "Kind:", kind)
		err = ctrlClient.Update(ctx, obj)
		if err != nil {
			return err
		}
	}
	return nil
}

// LogEndReconcile - Print the 'ending reconcile' message
func LogEndReconcile() {
	fmt.Println("################End Reconcile##############")
}

// GetModuleDefaultVersion looks up the module configVersion bundled with a
// given driver configVersion, from the single csm-releases.yaml source of
// truth (via the shared pkg/version package).
func GetModuleDefaultVersion(driverConfigVersion string, driverType csmv1.DriverType, moduleType csmv1.ModuleType, path string) (string, error) {
	releasesPath := filepath.Join(path, "common", "csm-releases.yaml")
	info, err := version.Load(releasesPath)
	if err != nil {
		return "", err
	}

	dType := driverType
	if driverType == csmv1.PowerScale {
		// use powerscale instead of isilon as the folder name is powerscale
		dType = csmv1.PowerScaleName
	}

	if moduleVer := info.ModuleVersion(string(dType), driverConfigVersion, string(moduleType)); moduleVer != "" {
		return moduleVer, nil
	}

	return "", fmt.Errorf("%s module for %s driver at version %s does not exist in file %s", moduleType, dType, driverConfigVersion, releasesPath)
}

func versionParser(version string) (int, int, int, error) {
	// strip v off of version string
	versionNoV := strings.TrimLeft(version, "v")
	// split by .
	versionPieces := strings.Split(versionNoV, ".")
	if len(versionPieces) != 3 {
		err := fmt.Errorf("version %+v not in correct version format, breaks down as: %+v", version, versionPieces)
		return -1, -1, -1, err
	}

	majorVersion, _ := strconv.Atoi(versionPieces[0])
	minorVersion, _ := strconv.Atoi(versionPieces[1])
	patchVersion, _ := strconv.Atoi(versionPieces[2])

	return majorVersion, minorVersion, patchVersion, nil
}

// compareVersions performs strict less-than comparison of two semantic versions.
// Returns -1 if v1 < v2, 0 if v1 == v2, 1 if v1 > v2.
func compareVersions(v1, v2 string) (int, error) {
	major1, minor1, patch1, err := versionParser(v1)
	if err != nil {
		return 0, err
	}

	major2, minor2, patch2, err := versionParser(v2)
	if err != nil {
		return 0, err
	}

	if major1 != major2 {
		if major1 < major2 {
			return -1, nil
		}
		return 1, nil
	}

	if minor1 != minor2 {
		if minor1 < minor2 {
			return -1, nil
		}
		return 1, nil
	}

	if patch1 != patch2 {
		if patch1 < patch2 {
			return -1, nil
		}
		return 1, nil
	}

	return 0, nil
}

// MinVersionCheck checks if the provided version meets or exceeds the minimum required version.
//
// Args:
//
//	minVersion string: The minimum required version in the format "vA.B.C".
//	version string: The version to be checked in the format "vA.B.C".
//
// Returns:
//
//	bool: True if the version meets or exceeds the minimum required version, false otherwise.
//	error: Any error encountered during version parsing.
func MinVersionCheck(minVersion string, version string) (bool, error) {
	cmp, err := compareVersions(version, minVersion)
	if err != nil {
		return false, err
	}
	return cmp >= 0, nil
}

func getConfigData(ctx context.Context, clusterID string, ctrlClient crclient.Client) ([]byte, error) {
	log := logger.GetLogger(ctx)
	secret := &corev1.Secret{}
	if err := ctrlClient.Get(ctx, t1.NamespacedName{
		Name:      clusterID,
		Namespace: ReplicationControllerNameSpace,
	}, secret); err != nil {
		if k8serror.IsNotFound(err) {
			return []byte("error"), fmt.Errorf("failed to find secret %s in namespace %s", clusterID, ReplicationControllerNameSpace)
		}
		log.Error(err, "Failed to query for secret. Warning - the controller pod may not start")
	}
	return secret.Data["data"], nil
}

// NewControllerRuntimeClientWrapper -
var NewControllerRuntimeClientWrapper = func(clusterConfigData []byte) (crclient.Client, error) {
	return k8sClient.NewControllerRuntimeClient(clusterConfigData)
}

// NewK8sClientWrapper -
var NewK8sClientWrapper = func(clusterConfigData []byte) (*kubernetes.Clientset, error) {
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(clusterConfigData)
	if err != nil {
		return nil, err
	}

	return kubernetes.NewForConfig(restConfig)
}

func getClusterCtrlClient(ctx context.Context, clusterID string, ctrlClient crclient.Client) (crclient.Client, error) {
	clusterConfigData, err := getConfigData(ctx, clusterID, ctrlClient)
	if err != nil {
		return nil, err
	}

	return NewControllerRuntimeClientWrapper(clusterConfigData)
}

func getClusterK8SClient(ctx context.Context, clusterID string, ctrlClient crclient.Client) (*kubernetes.Clientset, error) {
	clusterConfigData, err := getConfigData(ctx, clusterID, ctrlClient)
	if err != nil {
		return nil, err
	}

	return NewK8sClientWrapper(clusterConfigData)
}

// IsResiliencyModuleEnabled - check if resiliency module is enabled or not
func IsResiliencyModuleEnabled(_ context.Context, instance csmv1.ContainerStorageModule, _ ReconcileCSM) bool {
	for _, m := range instance.Spec.Modules {
		if m.Name == csmv1.Resiliency && m.Enabled {
			return true
		}
	}
	return false
}

// GetCluster - returns the client and ID of the cluster the operator is running on
func GetCluster(_ context.Context, r ReconcileCSM) ClusterConfig {
	clusterClient := ClusterConfig{
		ClusterCTRLClient: r.GetClient(),
		ClusterK8sClient:  r.GetK8sClient(),
		ClusterID:         DefaultSourceClusterID,
	}
	return clusterClient
}

// GetSecret - check if the secret is present
func GetSecret(ctx context.Context, name, namespace string, ctrlClient crclient.Client) (*corev1.Secret, error) {
	found := &corev1.Secret{}
	err := ctrlClient.Get(ctx, t1.NamespacedName{Name: name, Namespace: namespace}, found)
	if err != nil && k8serror.IsNotFound(err) {
		return nil, fmt.Errorf("no secrets found or error: %v", err)
	}
	return found, nil
}

// IsModuleEnabled - check if the module is enabled
func IsModuleEnabled(_ context.Context, instance csmv1.ContainerStorageModule, mod csmv1.ModuleType) (bool, csmv1.Module) {
	for _, m := range instance.Spec.Modules {
		if m.Name == mod && m.Enabled {
			return true, m
		}
	}

	return false, csmv1.Module{}
}

// IsModuleComponentEnabled - check if module components are enabled
func IsModuleComponentEnabled(ctx context.Context, instance csmv1.ContainerStorageModule, mod csmv1.ModuleType, componentType string) bool {
	moduleEnabled, module := IsModuleEnabled(ctx, instance, mod)
	if !moduleEnabled {
		return false
	}

	for _, c := range module.Components {
		if c.Name == componentType && *c.Enabled {
			return true
		}
	}

	return false
}

// HasModuleComponent - check if module component is present
func HasModuleComponent(instance csmv1.ContainerStorageModule, mod csmv1.ModuleType, componentType string) bool {
	module := instance.GetModule(mod)

	for _, c := range module.Components {
		if c.Name == componentType {
			return true
		}
	}
	return false
}

// AddModuleComponent - add a module component in the cr
func AddModuleComponent(instance *csmv1.ContainerStorageModule, mod csmv1.ModuleType, component csmv1.ContainerTemplate) {
	for i := range instance.Spec.Modules {
		if instance.Spec.Modules[i].Name == mod {
			instance.Spec.Modules[i].Components = append(instance.Spec.Modules[i].Components, component)
		}
	}
}

// Contains - check if slice contains the specified string
func Contains(slice []string, str string) bool {
	for _, v := range slice {
		if v == str {
			return true
		}
	}
	return false
}

// DetermineUnitTestRun will determine if this reconcile call is part of unit test run
func DetermineUnitTestRun(ctx context.Context) bool {
	log := logger.GetLogger(ctx)
	unitTestRun, boolErr := strconv.ParseBool(os.Getenv("UNIT_TEST"))
	if unitTestRun && boolErr == nil {
		log.Info("Running in unit tests mode")
	} else {
		unitTestRun = false
	}
	return unitTestRun
}

// IsValidUpgrade will check if upgrade of module/driver is allowed
func IsValidUpgrade[T CSMComponentType](ctx context.Context, oldVersion, newVersion string, csmComponentType T, operatorConfig OperatorConfig) (bool, error) {
	log := logger.GetLogger(ctx)

	// if versions are equal, it is a modification
	if oldVersion == newVersion {
		log.Infow("proceeding with modification of driver/module install")
		return true, nil
	}

	var minUpgradePath string
	var minDowngradePath string
	var err error
	var isUpgradeValid bool
	var isDowngradeValid bool

	log.Info("####oldVersion: ", oldVersion, " ###newVersion: ", newVersion)

	isUpgrade, _ := MinVersionCheck(oldVersion, newVersion)

	// if it is an upgrade
	if isUpgrade {
		log.Info("proceeding with valid upgrade of driver/module")
		minUpgradePath, err = getUpgradeInfo(ctx, operatorConfig, csmComponentType, newVersion)
		isUpgradeValid, _ = MinVersionCheck(minUpgradePath, oldVersion)
	} else {
		// if it is a downgrade
		log.Info("proceeding with valid downgrade of driver/module")
		minDowngradePath, err = getUpgradeInfo(ctx, operatorConfig, csmComponentType, oldVersion)
		isDowngradeValid, _ = MinVersionCheck(minDowngradePath, newVersion)
	}

	if err != nil {
		log.Infow("getUpgradeInfo not successful")
		return false, err
	}
	if isUpgradeValid || isDowngradeValid {
		log.Infof("proceeding with valid upgrade/downgrade of %s from version %s to version %s", csmComponentType, oldVersion, newVersion)
		return isUpgradeValid || isDowngradeValid, nil
	}

	log.Infof("not proceeding with invalid driver/module upgrade")
	return isUpgradeValid || isDowngradeValid, fmt.Errorf("upgrade/downgrade of %s from version %s to %s not valid", csmComponentType, oldVersion, newVersion)
}

func getUpgradeInfo[T CSMComponentType](ctx context.Context, operatorConfig OperatorConfig, csmCompType T, oldVersion string) (string, error) {
	log := logger.GetLogger(ctx)

	entity := string(csmCompType)
	if entity == string(csmv1.Authorization) {
		// The authorization module's upgrade path is tracked under the
		// authorization-proxy-server entity in csm-releases.yaml (the
		// module and the standalone auth server share one version lineage).
		entity = string(csmv1.AuthorizationServer)
	}

	releasesPath := filepath.Join(operatorConfig.ConfigDirectory, "common", "csm-releases.yaml")
	log.Debugw("getUpgradeInfo", "releasesPath", releasesPath, "entity", entity, "oldVersion", oldVersion)

	info, err := version.Load(releasesPath)
	if err != nil {
		log.Errorw("getUpgradeInfo failed", "Error", err.Error())
		return "", err
	}

	minUpgradePath := info.MinUpgradeFrom(entity, oldVersion)
	if minUpgradePath == "" {
		err := fmt.Errorf("no upgrade path found for %s %s in file %s", entity, oldVersion, releasesPath)
		log.Errorw("getUpgradeInfo failed", "Error", err.Error())
		return "", err
	}

	// Example return value: "v2.2.0"
	return minUpgradePath, nil
}

// GetCSMNamespaces returns the list of namespaces in the cluster that currently contain a CSM object
func GetCSMNamespaces(ctx context.Context, ctrlClient crclient.Client) ([]string, error) {
	// Set to store unique namespaces
	namespaceMap := make(map[string]struct{})

	csmList := &csmv1.ContainerStorageModuleList{}

	if err := ctrlClient.List(ctx, csmList); err != nil {
		return nil, fmt.Errorf("error listing csm resources: %w", err)
	}
	for _, csmResource := range csmList.Items {
		namespaceMap[csmResource.Namespace] = struct{}{}
	}

	// Convert set to slice
	var namespaces []string
	for namespace := range namespaceMap {
		namespaces = append(namespaces, namespace)
	}

	return namespaces, nil
}

// LoadDefaultComponents loads the default module components into cr
func LoadDefaultComponents(ctx context.Context, cr *csmv1.ContainerStorageModule, op OperatorConfig) error {
	log := logger.GetLogger(ctx)
	modules := []csmv1.ModuleType{csmv1.Observability}
	for _, module := range modules {
		if !cr.HasModule(module) {
			continue
		}

		defaultComps, err := getDefaultComponents(cr.GetDriverType(), module, op)
		if err != nil {
			log.Errorf("failed to get default components for %s: %v", module, err)
			return fmt.Errorf("failed to get default components for %s: %v", module, err)
		}
		// only load default components if module is enabled
		moduleEnabled, _ := IsModuleEnabled(ctx, *cr, module)
		if moduleEnabled {
			for _, comp := range defaultComps {
				if !HasModuleComponent(*cr, module, comp.Name) {
					log.Infof("Adding default component %s for %s ", comp.Name, module)
					AddModuleComponent(cr, csmv1.Observability, comp)
				}
			}
		}
	}

	return nil
}

func getDefaultComponents(driverType csmv1.DriverType, module csmv1.ModuleType, op OperatorConfig) ([]csmv1.ContainerTemplate, error) {
	file := fmt.Sprintf("%s/moduleconfig/%s/default-components.yaml", op.ConfigDirectory, module)
	buf, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, fmt.Errorf("failed to read file %s: %s", file, err.Error())
	}

	defaultCsm := new(csmv1.ContainerStorageModule)
	err = yamlUnmarshal(buf, &defaultCsm)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal default-components.yaml for %s: %s", module, err.Error())
	}

	defaultComps := defaultCsm.GetModule(module).Components
	if module == csmv1.Observability {
		if driverType == csmv1.PowerScale {
			driverType = csmv1.PowerScaleName
		}
		for i := range defaultComps {
			if strings.HasPrefix(defaultComps[i].Name, "metrics") {
				defaultComps[i].Name = strings.ReplaceAll(defaultComps[i].Name, "<CSI_DRIVER_TYPE>", string(driverType))
			}
		}
	}
	return defaultComps, nil
}

// SetContainerImage loops through objects to find deployment and set the image for container
func SetContainerImage(objects []crclient.Object, deploymentName, containerName, image string) {
	if len(objects) == 0 || len(deploymentName) == 0 || len(containerName) == 0 || len(image) == 0 {
		return
	}
	for _, object := range objects {
		deployment, ok := object.(*appsv1.Deployment)
		if !ok || !strings.EqualFold(deployment.Name, deploymentName) {
			continue
		}
		if len(deployment.Spec.Template.Spec.Containers) == 0 {
			break
		}
		for i := range deployment.Spec.Template.Spec.Containers {
			if strings.EqualFold(deployment.Spec.Template.Spec.Containers[i].Name, containerName) {
				deployment.Spec.Template.Spec.Containers[i].Image = image
			}
		}
	}
}

// fetch an environment variable's value by name
// or return an error if it is not defined/empty string
func GetEnvironmentVariable(varName string) (string, error) {
	value := os.Getenv(varName)
	if value == "" {
		return "", errors.New("environment variable is not defined: " + varName)
	}
	return value, nil
}

// GetVersion returns the corresponding config version of the CSM version
func GetVersion(ctx context.Context, cr *csmv1.ContainerStorageModule, op OperatorConfig) (string, error) {
	if cr.Spec.Version != "" {
		log := logger.GetLogger(ctx)
		releasesPath := filepath.Join(op.ConfigDirectory, "common", "csm-releases.yaml")
		info, err := version.Load(releasesPath)
		if err != nil {
			return "", fmt.Errorf("failed to read file %s: %s", releasesPath, err.Error())
		}

		driverType := cr.Spec.Driver.CSIDriverType
		if driverType == csmv1.PowerScale {
			// use powerscale instead of isilon as the folder name is powerscale
			driverType = csmv1.PowerScaleName
		}

		if driverType == "" {
			for _, m := range cr.Spec.Modules {
				if m.Name == csmv1.AuthorizationServer {
					driverType = csmv1.DriverType(csmv1.AuthorizationServer)
					break
				}
			}
		}

		supportedVersions, ok := info.SupportedCSMVersions(string(driverType))
		if !ok {
			log.Errorf("Unsupported platform %s", driverType)
			return "", fmt.Errorf("unsupported platform %s", driverType)
		}

		if configVersion := info.ConfigVersion(string(driverType), cr.Spec.Version); configVersion != "" {
			return configVersion, nil
		}

		log.Errorf("No custom resource configuration is available for CSM version %s. Supported CSM versions are: [%s]", cr.Spec.Version, strings.Join(supportedVersions, ", "))
		return "", fmt.Errorf("No custom resource configuration is available for CSM version %s. Supported CSM versions are: [%s]", cr.Spec.Version, strings.Join(supportedVersions, ", "))
	}
	configVersion := cr.Spec.Driver.ConfigVersion
	if configVersion == "" {
		for _, m := range cr.Spec.Modules {
			if m.Name == csmv1.AuthorizationServer {
				configVersion = m.ConfigVersion
				break
			}
		}
	}
	return configVersion, nil
}

// GetLatestCSMVersion returns the latest CSM version available in the version mapping
// for the given driver type. It reads csm-releases.yaml and returns the latest CSM version
// that supports the specified driver.
func GetLatestCSMVersion(ctx context.Context, driverType csmv1.DriverType, op OperatorConfig) (string, error) {
	log := logger.GetLogger(ctx)

	// Load csm-releases.yaml using the version package
	csmReleasesPath := filepath.Join(op.ConfigDirectory, "common", "csm-releases.yaml")
	info, err := version.Load(csmReleasesPath)
	if err != nil {
		return "", fmt.Errorf("failed to read version mapping file %s: %w", csmReleasesPath, err)
	}

	dt := driverType
	if dt == csmv1.PowerScale {
		dt = csmv1.PowerScaleName
	}

	// Check if the driver type exists in the version mapping
	_, ok := info.SupportedCSMVersions(string(dt))
	if !ok {
		return "", fmt.Errorf("no version mapping found for driver type %s", dt)
	}

	// Get the latest CSM version
	latestVersion := info.CSMVersion(version.Latest)
	if latestVersion == "" {
		return "", fmt.Errorf("no CSM versions available")
	}

	log.Infof("Latest CSM version for driver %s: %s", dt, latestVersion)
	return latestVersion, nil
}

// ResolveVersionFromConfigMap returns the configmap if it exists
func ResolveVersionFromConfigMap(ctx context.Context, ctrlClient client.Client, cr *csmv1.ContainerStorageModule) (matched VersionSpec, err error) {
	// Fetch the ConfigMap
	cm, err := FetchConfigMap(ctx, ctrlClient)
	if err != nil {
		return matched, err
	}

	// Update (resolve) using the ConfigMap contents
	matched, err = UpdateUsingConfigMap(ctx, cr, cm)
	if err != nil {
		return matched, err
	}

	return matched, nil
}

// FetchConfigMap looks up the csm-images ConfigMap in the operator namespace
// (POD_NAMESPACE, defaulting to dell-csm-operator). If the ConfigMap is not found, it returns a zero-value
// ConfigMap so that callers (e.g. GetFinalImage) fall back to the shipped
// default image templates. Any other error (RBAC, API server) is returned to
// the caller so it is not silently swallowed.
func FetchConfigMap(ctx context.Context, ctrlClient client.Client) (corev1.ConfigMap, error) {
	var cm corev1.ConfigMap
	log := logger.GetLogger(ctx)

	operatorNS := GetOperatorNamespace()
	configMapName := types.NamespacedName{
		Name:      CSMImages,
		Namespace: operatorNS,
	}
	if err := ctrlClient.Get(ctx, configMapName, &cm); err != nil {
		if k8serror.IsNotFound(err) {
			log.Infow("csm-images ConfigMap not found in operator namespace, using default image resolution",
				"namespace", operatorNS)
			return cm, nil
		}
		log.Errorw("Failed to fetch csm-images ConfigMap",
			"namespace", operatorNS,
			"error", err.Error())
		return cm, fmt.Errorf("error fetching ConfigMap %s/%s: %w", operatorNS, CSMImages, err)
	}

	log.Infow("Using csm-images ConfigMap to resolve image mappings",
		"namespace", operatorNS,
		"name", CSMImages)
	return cm, nil
}

func ValidateConfigMap(version VersionSpec) error {
	// validate that each key has a value. no key is left empty
	for key, val := range version.Images {
		if val == "" {
			return fmt.Errorf("value for key %q is empty", key)
		}
	}
	return nil
}

func UpdateUsingConfigMap(ctx context.Context, csm *csmv1.ContainerStorageModule, cm corev1.ConfigMap) (matched VersionSpec, err error) {
	if len(cm.Data) == 0 {
		return matched, nil
	}

	versionsYAML := strings.TrimSpace(cm.Data["versions.yaml"])
	if versionsYAML == "" {
		return matched, nil
	}

	// Unmarshal the version list under "versions.yaml"
	var versions []VersionSpec
	if err = yaml.Unmarshal([]byte(versionsYAML), &versions); err != nil {
		return matched, err
	}

	// Find a match for the high-level CSM CR version
	versionFound := false
	for _, v := range versions {
		if v.Version == csm.Spec.Version {
			matched = v
			versionFound = true
			break
		}
	}

	if !versionFound {
		log := logger.GetLogger(ctx)
		log.Infow("Version not found in ConfigMap versions.yaml, falling back to default image resolution",
			"version", csm.Spec.Version)
		return VersionSpec{}, nil
	}

	// Validate the matched version
	if err = ValidateConfigMap(matched); err != nil {
		return matched, err
	}

	return matched, nil
}

// ResolveImage returns an image reference combining a custom registry with an
// existing image path or name. If retainImageRegistryPath is true, the original
// path segment (e.g., "org/repo/image:tag") is preserved while removing any
// registry domain from imageFile. If customRegistry is empty,
// the original imageFile is returned unchanged.
func ResolveImage(ctx context.Context, originalImageFile string, cr csmv1.ContainerStorageModule) string {
	customRegistry := strings.TrimSpace(cr.Spec.CustomRegistry)
	if customRegistry == "" {
		// customRegistry is not set - use the original image registry
		return originalImageFile
	}

	retainImageRegistryPath := cr.Spec.RetainImageRegistryPath
	imageFile := strings.TrimSpace(originalImageFile)

	log := logger.GetLogger(ctx)

	if retainImageRegistryPath {
		// Retain the repository path (e.g., "dell/container-storage-modules/...").
		// If the image contains a registry domain (has a dot or "localhost"),
		// strip the domain and keep only the path segment.
		parts := strings.SplitN(imageFile, "/", 2)
		if len(parts) == 2 {
			isDomain := strings.Contains(parts[0], ".") || parts[0] == "localhost"
			if isDomain {
				imageFile = parts[1]
			}
		}
	} else {
		// Keep only the final image name: e.g., "repo/image:tag" -> "image:tag".
		if i := strings.LastIndexByte(imageFile, '/'); i != -1 {
			imageFile = imageFile[i+1:]
		}
	}

	resolvedPath := fmt.Sprintf("%s/%s", customRegistry, imageFile)
	log.Info("ResolveImage, resolved Image path ", resolvedPath)

	return resolvedPath
}

func ValidateCustomRegistry(ctx context.Context, registry string) error {
	registry = strings.TrimSpace(registry)
	log := logger.GetLogger(ctx)

	// Check if custom registry is mentioned in the CR
	if registry == "" {
		log.Info("Custom registry is not mentioned in the CR")
		return nil
	}

	// Check if URL scheme is valid
	customRegistryURL := strings.TrimRight(registry, "/")
	if !strings.HasPrefix(customRegistryURL, "http://") && !strings.HasPrefix(customRegistryURL, "https://") {
		customRegistryURL = "http://" + customRegistryURL
	}

	u, err := url.Parse(customRegistryURL)
	if err == nil && (u.Scheme == "" || u.Host == "") {
		err = fmt.Errorf("invalid custom registry %q", registry)
	}
	if err != nil {
		log.Error(err, "ValidateCustomRegistry, Invalid custom registry in the CR file, customRegistry ", registry)
		return err
	}

	log.Info("ValidateCustomRegistry, custom registry URL scheme is valid")
	return nil
}

// GetImageField returns the image field from the yaml string
func GetImageField(YamlString string) string {
	var image string
	lines := strings.Split(YamlString, "\n")
	if len(lines) == 1 {
		return YamlString
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)

		if strings.HasPrefix(line, "image:") {
			image = strings.TrimSpace(strings.TrimPrefix(line, "image:"))
		}
	}
	return image
}

// GetFinalImage returns the final image
func GetFinalImage(ctx context.Context, cr csmv1.ContainerStorageModule, matched VersionSpec, component csmv1.ContainerTemplate, YamlString string) string {
	var finalImage string
	if matched.Version != "" {
		if img := matched.Images[component.Name]; img != "" {
			return img
		}
	}
	if cr.Spec.CustomRegistry != "" {
		return ResolveImage(ctx, GetImageField(YamlString), cr)
	}
	if component.Image != "" {
		return string(component.Image)
	}
	finalImage = GetImageField(YamlString)
	return finalImage
}

// SupportsDriverMetrics returns true if the driver supports built-in metrics.
// Both "isilon" and "powerscale" aliases are accepted for PowerScale.
func SupportsDriverMetrics(driverType csmv1.DriverType) bool {
	return driverType == csmv1.PowerFlex ||
		driverType == csmv1.PowerScale ||
		driverType == csmv1.PowerScaleName ||
		driverType == csmv1.PowerMax ||
		driverType == csmv1.PowerStore
}
