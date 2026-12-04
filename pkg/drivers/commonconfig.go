// Copyright (c) Dell Inc. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package drivers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/logger"
	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	acorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	metacv1 "k8s.io/client-go/applyconfigurations/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// nvmeCLIHostRootMessage is the operator and Helm wording for a host-root path rejected by
// the PowerFlex node DaemonSet.
const nvmeCLIHostRootMessage = "the nvme-cli binary must be in a subdirectory, not directly under the host root (/); " +
	"mounting / would expose the whole host filesystem. Example: /opt/nvme-cli/nvme"

// ValidateNVMeCLIPath rejects a configured nvme-cli path whose parent directory is the host
// root. Reconciliation fails with a clear message instead of rendering a DaemonSet that
// host-mounts /.
//
// PowerFlex only. PowerStore and PowerMax already mount the whole host filesystem at
// /noderoot, so a host-root path needs no extra volume there and nothing is rejected.
func ValidateNVMeCLIPath(cr csmv1.ContainerStorageModule) error {
	if cr.Spec.Driver.CSIDriverType != "powerflex" || cr.Spec.Driver.Node == nil {
		return nil
	}
	nvmeCLIPath := ""
	for _, env := range cr.Spec.Driver.Node.Envs {
		if env.Name == CsiNVMeCLIPath {
			nvmeCLIPath = env.Value
		}
	}
	nvmeCLIPath = strings.TrimSpace(nvmeCLIPath)
	if nvmeCLIPath == "" || !filepath.IsAbs(nvmeCLIPath) {
		return nil
	}
	if filepath.Dir(filepath.Clean(nvmeCLIPath)) == "/" {
		return fmt.Errorf("%s %q is not supported: %s", CsiNVMeCLIPath, nvmeCLIPath, nvmeCLIHostRootMessage)
	}
	return nil
}

func recordMatchedContainerImage(matched *operatorutils.VersionSpec, containerName, image string) {
	if matched == nil || containerName == "" || image == "" {
		return
	}
	if matched.Images == nil {
		matched.Images = make(map[string]string)
	}
	matched.Images[containerName] = image
}

var defaultVolumeConfigName = map[csmv1.DriverType]string{
	csmv1.PowerScaleName: "isilon-configs",
	csmv1.PowerStore:     PowerStoreConfigVolumeMount,
}

const (
	ConfigParamsFile = "driver-config-params.yaml"
	// CSMNameSpace - namespace CSM is found in. Needed for cases where pod namespace is not namespace of CSM
	CSMNameSpace = "<CSM_NAMESPACE>"

	// CsiLogLevel - Defines the log level
	CsiLogLevel = "<CSI_LOG_LEVEL>"

	// CsiLogFormat - Defines the log format
	CsiLogFormat = "<CSI_LOG_FORMAT>"

	// OtelCollectorAddress - Defines the otel collector address
	OtelCollectorAddress = "<OTEL_COLLECTOR_ADDRESS>"

	// CsiLogFormat - Defines the log format for cosi
	CosiLogLevel = "COSI_LOG_LEVEL"

	// CsiLogFormat - Defines the log format for cosi
	CosiLogFormat = "COSI_LOG_FORMAT"

	// Pre-mount file system check/repair feature configuration
	CsiFsCheckEnabled = "X_CSI_FS_CHECK_ENABLED"
	CsiFsCheckMode    = "X_CSI_FS_CHECK_MODE"

	// CsiSpaceReclamationEnabled - Enable/Disable Space Reclamation
	CsiSpaceReclamationEnabled = "X_CSI_SPACE_RECLAMATION_ENABLED"

	// CsiSpaceReclamationSchedule - Space Reclamation Schedule
	CsiSpaceReclamationSchedule = "X_CSI_SPACE_RECLAMATION_SCHEDULE"

	// CsiSpaceReclamationMaxConcurrent - Space Reclamation Max Concurrent
	CsiSpaceReclamationMaxConcurrent = "X_CSI_SPACE_RECLAMATION_MAX_CONCURRENT"

	// CsiSpaceReclamationTimeOut - Space Reclamation Timeout
	CsiSpaceReclamationTimeOut = "X_CSI_SPACE_RECLAMATION_TIMEOUT"

	// CsiNVMeCLIPath - Absolute nvme-cli binary path for the node driver container
	CsiNVMeCLIPath = "X_CSI_NVME_CLI_PATH"
)

// dropEmptyEnv removes name from envs when its value is empty or whitespace-only, so an
// optional variable declared in a template is absent unless the CR sets it.
func dropEmptyEnv(envs []acorev1.EnvVarApplyConfiguration, name string) []acorev1.EnvVarApplyConfiguration {
	return slices.DeleteFunc(envs, func(e acorev1.EnvVarApplyConfiguration) bool {
		return e.Name != nil && *e.Name == name && e.ValueFrom == nil &&
			(e.Value == nil || strings.TrimSpace(*e.Value) == "")
	})
}

func EnvToPlaceholder(envName string) string {
	return "<" + envName + ">"
}

func SubstituteEnvVar(yamlString, varName, value string) string {
	return strings.ReplaceAll(yamlString, EnvToPlaceholder(varName), value)
}

func SubstituteOptionalYAMLLine(yamlString, placeholder, value string) string {
	if value != "" {
		return strings.ReplaceAll(yamlString, placeholder, value)
	}

	if !strings.Contains(yamlString, placeholder) {
		return yamlString
	}

	lines := strings.SplitAfter(yamlString, "\n")
	var b strings.Builder
	for _, line := range lines {
		if strings.Contains(strings.TrimSpace(line), placeholder) {
			continue
		}
		b.WriteString(line)
	}

	return b.String()
}

// GetController get controller yaml
func GetController(ctx context.Context, cr csmv1.ContainerStorageModule, operatorConfig operatorutils.OperatorConfig, driverName csmv1.DriverType, matched operatorutils.VersionSpec) (*operatorutils.ControllerYAML, error) {
	log := logger.GetLogger(ctx)
	driverType := cr.Spec.Driver.CSIDriverType
	version, err := operatorutils.GetVersion(ctx, &cr, operatorConfig)
	if err != nil {
		return nil, err
	}
	controllerPath := fmt.Sprintf("%s/driverconfig/%s/%s/controller.yaml", operatorConfig.ConfigDirectory, driverName, version)
	log.Debugw("GetController", "controllerPath", controllerPath)
	buf, err := os.ReadFile(filepath.Clean(controllerPath))
	if err != nil {
		log.Errorw("GetController failed", "Error", err.Error())
		return nil, err
	}

	YamlString := operatorutils.ModifyCommonCR(string(buf), cr)
	if driverType == "powerstore" {
		YamlString = ModifyPowerstoreCR(YamlString, cr, "Controller")
	}
	log.Debugw("DriverSpec ", cr.Spec)
	switch driverType {
	case csmv1.Unity:
		YamlString = ModifyUnityCR(YamlString, cr, "Controller")
	case csmv1.PowerFlex:
		YamlString = ModifyPowerflexCR(YamlString, cr, "Controller")
	case csmv1.PowerMax:
		YamlString = ModifyPowermaxCR(YamlString, cr, "Controller")
	case csmv1.PowerScale:
		YamlString = ModifyPowerScaleCR(YamlString, cr, "Controller")
	case csmv1.Cosi:
		YamlString, err = ModifyCosiCR(YamlString, cr, "Controller")
		if err != nil {
			return nil, err
		}
	}

	driverYAML, err := operatorutils.GetDriverYaml(YamlString, "Deployment")
	if err != nil {
		log.Errorw("GetController get Deployment failed", "Error", err.Error())
		return nil, err
	}

	controllerYAML := driverYAML.(operatorutils.ControllerYAML)

	// if using a minimal manifest, replicas may not be present.
	if cr.Spec.Driver.Replicas != 0 {
		controllerYAML.Deployment.Spec.Replicas = &cr.Spec.Driver.Replicas
	}

	if cr.Spec.Driver.Controller != nil && len(cr.Spec.Driver.Controller.Tolerations) != 0 {
		tols := make([]acorev1.TolerationApplyConfiguration, 0)
		for _, t := range cr.Spec.Driver.Controller.Tolerations {
			log.Debugw("Adding toleration", "t", t)
			toleration := acorev1.Toleration()
			toleration.WithKey(t.Key)
			toleration.WithOperator(t.Operator)
			toleration.WithValue(t.Value)
			toleration.WithEffect(t.Effect)
			if t.TolerationSeconds != nil {
				toleration.WithTolerationSeconds(*t.TolerationSeconds)
			}
			tols = append(tols, *toleration)
		}

		controllerYAML.Deployment.Spec.Template.Spec.Tolerations = tols
	}

	if cr.Spec.Driver.Controller != nil && cr.Spec.Driver.Controller.NodeSelector != nil {
		controllerYAML.Deployment.Spec.Template.Spec.NodeSelector = cr.Spec.Driver.Controller.NodeSelector
	}

	// Driver container image override priority (highest wins):
	//
	//   1. ConfigMap version match (spec.version) -- image resolved from the
	//      csm-images ConfigMap via VersionSpec.Images[driverType]. This is
	//      the "managed versioning" path where the operator picks images
	//      automatically based on the requested version.
	//
	//   2. Custom registry (spec.customRegistry) -- the template image path
	//      is re-rooted under the user-supplied registry prefix. Only valid
	//      when spec.version is set (CEL validation enforces this).
	//
	//   3. Explicit image (spec.driver.common.image) -- the user provides a
	//      fully-qualified image in the CR. This is the configVersion path
	//      where the user manages image references directly. configVersion
	//      is deprecated in favor of spec.version; this path remains for
	//      backward compatibility.
	//
	//   4. Template default -- if none of the above apply, the image baked
	//      into the operatorconfig YAML template is used as-is.
	//
	// Sidecar containers follow a similar chain via UpdateSideCarApply and
	// are intentionally skipped here to avoid double-resolution.
	matchedDriverImage := ""
	if matched.Version != "" {
		if img := matched.Images[string(cr.Spec.Driver.CSIDriverType)]; img != "" {
			matchedDriverImage = img
		}
	}

	useOperatorSidecarImages := operatorutils.UseOperatorSidecarImages(string(driverName), version, operatorConfig)
	containers := controllerYAML.Deployment.Spec.Template.Spec.Containers
	newcontainers := make([]acorev1.ContainerApplyConfiguration, 0)
	for i, c := range containers {
		if c.Name != nil && (string(*c.Name) == "driver" || string(*c.Name) == "objectstorage-provisioner") {
			if matchedDriverImage != "" {
				// Priority 1: ConfigMap version match
				img := matchedDriverImage
				c.Image = &img
				recordMatchedContainerImage(&matched, string(*c.Name), matchedDriverImage)
				log.Infow("Matched container image override", "container", string(*c.Name), "image", matchedDriverImage)
				// Clear after use so it isn't applied to a second container
				matchedDriverImage = ""
			} else if cr.Spec.CustomRegistry != "" {
				// Priority 2: Custom registry prefix
				resolvedImagePath := operatorutils.ResolveImage(ctx, string(*c.Image), cr)
				c.Image = &resolvedImagePath
			} else {
				// Priority 3: Explicit image from CR spec (falls through to
				// priority 4 / template default if Common.Image is empty)
				if cr.Spec.Driver.Common != nil {
					if cr.Spec.Driver.Common.Image != "" {
						image := string(cr.Spec.Driver.Common.Image)
						c.Image = &image
					}
				}
			}

			var commonEnvs, controllerEnvs []corev1.EnvVar
			if cr.Spec.Driver.Common != nil {
				commonEnvs = cr.Spec.Driver.Common.Envs
			}
			if cr.Spec.Driver.Controller != nil {
				controllerEnvs = cr.Spec.Driver.Controller.Envs
			}
			containers[i].Env = operatorutils.ReplaceAllApplyCustomEnvs(c.Env, commonEnvs, controllerEnvs)
			c.Env = containers[i].Env

			SetDriverMetrics(driverType, cr, &c)
			SetDriverMetricsPort(driverType, cr, &c)
		}

		removeContainer := false
		if string(*c.Name) == "csi-external-health-monitor-controller" || string(*c.Name) == "external-health-monitor" {
			removeContainer = true
		}
		for _, s := range cr.Spec.Driver.SideCars {
			if s.Name == *c.Name {
				if s.Enabled == nil {
					if string(*c.Name) == "csi-external-health-monitor-controller" || string(*c.Name) == "external-health-monitor" {
						removeContainer = true
						log.Infow("Container to be removed", "name", *c.Name)
						break
					}
					removeContainer = false
					log.Infow("Container to be enabled", "name", *c.Name)
					break
				} else if !*s.Enabled {
					removeContainer = true
					log.Infow("Container to be removed", "name", *c.Name)
				} else {
					removeContainer = false
					log.Infow("Container to be enabled", "name", *c.Name)
				}
				break
			}
		}
		if !removeContainer {
			if useOperatorSidecarImages {
				operatorutils.ReplaceAllContainerImageApply(operatorConfig.K8sVersion, &c)
			}
			// Skip UpdateSideCarApply for the driver container — its image was
			// already resolved above (ConfigMap / CustomRegistry / Default).
			// Running it again would double-resolve the image, which corrupts
			// the path when retainImageRegistryPath is true.
			if string(*c.Name) != "driver" && string(*c.Name) != "objectstorage-provisioner" {
				operatorutils.UpdateSideCarApply(ctx, cr.Spec.Driver.SideCars, &c, cr, matched)
			}
			newcontainers = append(newcontainers, c)
		}

	}

	controllerYAML.Deployment.Spec.Template.Spec.Containers = newcontainers
	// Update volumes
	for i, v := range controllerYAML.Deployment.Spec.Template.Spec.Volumes {
		newV := new(acorev1.VolumeApplyConfiguration)
		if *v.Name == "certs" {
			if driverType == "isilon" || driverType == "powerflex" {
				newV, err = getApplyCertVolume(cr)
			}
			if driverType == "unity" {
				newV, err = getApplyCertVolumeUnity(cr)
			}
			if driverType == "powermax" {
				newV, err = getApplyCertVolumePowermax(cr)
			}
			if driverType == "powerstore" {
				newV, err = getApplyCertVolumePowerstore(cr)
			}
			if err != nil {
				log.Errorw("GetController spec template volumes", "Error", err.Error())
				return nil, err
			}
			controllerYAML.Deployment.Spec.Template.Spec.Volumes[i] = *newV
		}
		if *v.Name == defaultVolumeConfigName[driverName] && cr.Spec.Driver.AuthSecret != "" {
			controllerYAML.Deployment.Spec.Template.Spec.Volumes[i].Secret.SecretName = &cr.Spec.Driver.AuthSecret
		}

	}

	if operatorutils.SupportsDriverMetrics(driverType) && isDriverMetricsTLSEnabled(cr) {
		metricsTLSVolName := "metrics-tls"
		metricsTLSSecretName := cr.Spec.Driver.Metrics.TLSCertSecret
		dynamicallyAddVolume(
			&controllerYAML.Deployment.Spec.Template.Spec.Volumes,
			acorev1.VolumeApplyConfiguration{
				Name: &metricsTLSVolName,
				VolumeSourceApplyConfiguration: acorev1.VolumeSourceApplyConfiguration{
					Secret: &acorev1.SecretVolumeSourceApplyConfiguration{
						SecretName: &metricsTLSSecretName,
					},
				},
			},
		)
	}

	crUID := cr.GetUID()
	bController := true
	bOwnerDeletion := cr.Spec.Driver.ForceRemoveDriver != nil && !*cr.Spec.Driver.ForceRemoveDriver
	kind := cr.Kind
	v1 := "storage.dell.com/v1"
	controllerYAML.Deployment.OwnerReferences = []metacv1.OwnerReferenceApplyConfiguration{
		{
			APIVersion:         &v1,
			Controller:         &bController,
			BlockOwnerDeletion: &bOwnerDeletion,
			Kind:               &kind,
			Name:               &cr.Name,
			UID:                &crUID,
		},
	}

	return &controllerYAML, nil
}

// isDriverMetricsTLSEnabled checks if metrics TLS is specifically enabled in the CR.
// This function checks the user configuration to determine if the metrics endpoint
// should be served over HTTPS using a TLS certificate secret.
// Note: This should be used in conjunction with operatorutils.SupportsDriverMetrics()
// which checks if the driver type supports metrics feature at all.
func isDriverMetricsTLSEnabled(cr csmv1.ContainerStorageModule) bool {
	return cr.Spec.Driver.Metrics != nil && cr.Spec.Driver.Metrics.Enabled && cr.Spec.Driver.Metrics.TLSCertSecret != ""
}

func dynamicallyAddVolume(volumes *[]acorev1.VolumeApplyConfiguration, vol acorev1.VolumeApplyConfiguration) {
	contains := slices.ContainsFunc(*volumes,
		func(v acorev1.VolumeApplyConfiguration) bool { return *v.Name == *vol.Name },
	)
	if !contains {
		*volumes = append(*volumes, vol)
	}
}

func dynamicallyUpsertEnvironmentVariable(ct *acorev1.ContainerApplyConfiguration, envVar acorev1.EnvVarApplyConfiguration) {
	for i, existing := range ct.Env {
		if *existing.Name == *envVar.Name {
			ct.Env[i] = envVar
			return
		}
	}
	ct.Env = append(ct.Env, envVar)
}

// SetDriverMetrics mounts the TLS cert volume and sets the cert/key env vars for
// drivers that expose a metrics endpoint secured with a user-provided secret.
// Both "isilon" (csmv1.PowerScale) and "powerscale" (csmv1.PowerScaleName) are
// accepted because the controller remaps the CSIDriverType from "isilon" to
// "powerscale" before calling GetNode, so both aliases must be handled here.
func SetDriverMetrics(driverType csmv1.DriverType, cr csmv1.ContainerStorageModule, c *acorev1.ContainerApplyConfiguration) {
	if !operatorutils.SupportsDriverMetrics(driverType) {
		return
	}
	if !isDriverMetricsTLSEnabled(cr) {
		return
	}
	metricsTLSVolName := "metrics-tls"
	metricsTLSMountPath := "/etc/metrics-tls"
	readOnly := true
	certEnvName := "X_CSI_METRICS_TLS_CERT_FILE"
	certFile := "/etc/metrics-tls/tls.crt"
	keyEnvName := "X_CSI_METRICS_TLS_KEY_FILE"
	keyFile := "/etc/metrics-tls/tls.key"
	dynamicallyMountVolume(c, acorev1.VolumeMountApplyConfiguration{Name: &metricsTLSVolName, MountPath: &metricsTLSMountPath, ReadOnly: &readOnly})
	dynamicallyUpsertEnvironmentVariable(c, acorev1.EnvVarApplyConfiguration{Name: &certEnvName, Value: &certFile})
	dynamicallyUpsertEnvironmentVariable(c, acorev1.EnvVarApplyConfiguration{Name: &keyEnvName, Value: &keyFile})
}

// SetDriverMetricsPort updates the driver's metrics container port when a custom metrics
// port is configured in the CR. This is applied even when metrics are disabled so hostNetwork
// deployments can avoid port conflicts in constrained test environments.
func SetDriverMetricsPort(driverType csmv1.DriverType, cr csmv1.ContainerStorageModule, c *acorev1.ContainerApplyConfiguration) {
	if !operatorutils.SupportsDriverMetrics(driverType) {
		return
	}
	if cr.Spec.Driver.Metrics == nil || cr.Spec.Driver.Metrics.Port == 0 {
		return
	}
	customPort := cr.Spec.Driver.Metrics.Port
	for i := range c.Ports {
		if c.Ports[i].Name != nil && *c.Ports[i].Name == "metrics" {
			c.Ports[i].ContainerPort = &customPort
		}
	}
}

// GetNode get node yaml
func GetNode(ctx context.Context, cr csmv1.ContainerStorageModule, operatorConfig operatorutils.OperatorConfig, driverType csmv1.DriverType, filename string, ct client.Client, matched operatorutils.VersionSpec) (*operatorutils.NodeYAML, error) {
	log := logger.GetLogger(ctx)
	if err := ValidateNVMeCLIPath(cr); err != nil {
		log.Errorw("GetNode failed", "Error", err.Error())
		return nil, err
	}
	version, err := operatorutils.GetVersion(ctx, &cr, operatorConfig)
	if err != nil {
		return nil, err
	}
	configMapPath := fmt.Sprintf("%s/driverconfig/%s/%s/%s", operatorConfig.ConfigDirectory, driverType, version, filename)
	log.Debugw("GetNode", "configMapPath", configMapPath)
	buf, err := os.ReadFile(filepath.Clean(configMapPath))
	if err != nil {
		log.Errorw("GetNode failed", "Error", err.Error())
		return nil, err
	}

	YamlString := operatorutils.ModifyCommonCR(string(buf), cr)
	if cr.Spec.Driver.CSIDriverType == "powerstore" {
		YamlString = ModifyPowerstoreCR(YamlString, cr, "Node")
	}
	if cr.Spec.Driver.CSIDriverType == "powerflex" {
		YamlString = ModifyPowerflexCR(YamlString, cr, "Node")
	}
	if cr.Spec.Driver.CSIDriverType == "unity" {
		YamlString = ModifyUnityCR(YamlString, cr, "Node")
	}
	if cr.Spec.Driver.CSIDriverType == "powermax" {
		YamlString = ModifyPowermaxCR(YamlString, cr, "Node")
	}
	if cr.Spec.Driver.CSIDriverType == "isilon" {
		YamlString = ModifyPowerScaleCR(YamlString, cr, "Node")
	}

	driverYAML, err := operatorutils.GetDriverYaml(YamlString, "DaemonSet")
	if err != nil {
		log.Errorw("GetNode Daemonset failed", "Error", err.Error())
		return nil, err
	}

	nodeYaml := driverYAML.(operatorutils.NodeYAML)

	if cr.Spec.Driver.DNSPolicy != "" {
		dnspolicy := corev1.DNSPolicy(cr.Spec.Driver.DNSPolicy)
		nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.DNSPolicy = &dnspolicy
	}
	defaultDNSPolicy := corev1.DNSClusterFirstWithHostNet
	if cr.Spec.Driver.DNSPolicy == "" {
		nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.DNSPolicy = &defaultDNSPolicy
	}

	if cr.Spec.Driver.Node != nil && len(cr.Spec.Driver.Node.Tolerations) != 0 {
		tols := make([]acorev1.TolerationApplyConfiguration, 0)
		for _, t := range cr.Spec.Driver.Node.Tolerations {
			toleration := acorev1.Toleration()
			toleration.WithKey(t.Key)
			toleration.WithOperator(t.Operator)
			toleration.WithValue(t.Value)
			toleration.WithEffect(t.Effect)
			if t.TolerationSeconds != nil {
				toleration.WithTolerationSeconds(*t.TolerationSeconds)
			}
			tols = append(tols, *toleration)
		}

		nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Tolerations = tols
	}

	if cr.Spec.Driver.Node != nil && cr.Spec.Driver.Node.NodeSelector != nil {
		nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.NodeSelector = cr.Spec.Driver.Node.NodeSelector
	}

	// Driver container image override -- same priority as GetController:
	// 1. ConfigMap version match, 2. CustomRegistry, 3. Common.Image, 4. Template default.
	found := false
	var image string
	var mdmInitContainerImage string
	for k, v := range matched.Images {
		if k == string(cr.Spec.Driver.CSIDriverType) {
			image = v
			mdmInitContainerImage = v
			found = true
			break
		}
	}

	useOperatorSidecarImages := operatorutils.UseOperatorSidecarImages(string(driverType), version, operatorConfig)
	containers := nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Containers
	newcontainers := make([]acorev1.ContainerApplyConfiguration, 0)
	for i, c := range containers {
		if c.Name != nil && string(*c.Name) == "driver" {
			if found {
				// Priority 1: ConfigMap version match
				c.Image = &image
				recordMatchedContainerImage(&matched, string(*c.Name), image)
			} else if cr.Spec.CustomRegistry != "" {
				// Priority 2: Custom registry prefix
				resolvedImagePath := operatorutils.ResolveImage(ctx, string(*c.Image), cr)
				c.Image = &resolvedImagePath
			} else {
				// Priority 3: Explicit image from CR spec
				if cr.Spec.Driver.Common != nil {
					// With minimal, this will override the node image if the driver image is overridden.
					if cr.Spec.Driver.Common.Image != "" {
						image := string(cr.Spec.Driver.Common.Image)
						c.Image = &image
					}
				}
			}

			var commonEnvs, nodeEnvs []corev1.EnvVar
			if cr.Spec.Driver.Common != nil {
				commonEnvs = cr.Spec.Driver.Common.Envs
			}
			if cr.Spec.Driver.Node != nil {
				nodeEnvs = cr.Spec.Driver.Node.Envs
			}
			containers[i].Env = dropEmptyEnv(operatorutils.ReplaceAllApplyCustomEnvs(c.Env, commonEnvs, nodeEnvs), CsiNVMeCLIPath)
			c.Env = containers[i].Env

			SetDriverMetrics(driverType, cr, &c)
			SetDriverMetricsPort(driverType, cr, &c)
		}
		removeContainer := false
		if string(*c.Name) == "sdc-monitor" {
			removeContainer = true
		}
		for _, s := range cr.Spec.Driver.SideCars {
			if s.Name == *c.Name {
				if s.Enabled == nil {
					if string(*c.Name) == "sdc-monitor" {
						removeContainer = true
						log.Infow("Container to be removed", "name", *c.Name)
					} else {
						removeContainer = false
						log.Infow("Container to be enabled", "name", *c.Name)
					}
				} else if !*s.Enabled {
					removeContainer = true
					log.Infow("Container to be removed", "name", *c.Name)
				} else {
					removeContainer = false
					log.Infow("Container to be enabled", "name", *c.Name)
				}
				break
			}
		}
		if !removeContainer {
			if useOperatorSidecarImages {
				operatorutils.ReplaceAllContainerImageApply(operatorConfig.K8sVersion, &containers[i])
			}
			// Skip UpdateSideCarApply for the driver container — its image was
			// already resolved above (ConfigMap / CustomRegistry / Default).
			// Running it again would double-resolve the image, which corrupts
			// the path when retainImageRegistryPath is true.
			if string(*c.Name) != "driver" && string(*c.Name) != "objectstorage-provisioner" {
				operatorutils.UpdateSideCarApply(ctx, cr.Spec.Driver.SideCars, &containers[i], cr, matched)
			}
			newcontainers = append(newcontainers, c)
		}
	}

	nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Containers = newcontainers

	if cr.Spec.Driver.CSIDriverType == "powerflex" && GetNVMeCLIHostDir(cr) == "" {
		_ = RemoveVolume(&nodeYaml.DaemonSetApplyConfig, PowerFlexNVMeCLIVolume)
	}

	var updatedCr csmv1.ContainerStorageModule
	if cr.Spec.Driver.CSIDriverType == "powerflex" {
		updatedCr, err = SetSDCinitContainers(ctx, cr, ct)
		if err != nil {
			log.Errorw("Failed to set SDC init container", "Error", err.Error())
			return nil, err
		}
	}

	initcontainers := make([]acorev1.ContainerApplyConfiguration, 0)
	sdcEnabled := true
	if updatedCr.Spec.Driver.Node != nil {
		for _, env := range updatedCr.Spec.Driver.Node.Envs {
			if env.Name == "X_CSI_SDC_ENABLED" && env.Value == "false" {
				sdcEnabled = false
			}
		}
	}
	for _, ic := range nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.InitContainers {
		if *ic.Name != "sdc" || sdcEnabled {
			initcontainers = append(initcontainers, ic)
		}
	}

	for i := range initcontainers {
		if useOperatorSidecarImages {
			operatorutils.ReplaceAllContainerImageApply(operatorConfig.K8sVersion, &initcontainers[i])
		}
		operatorutils.UpdateInitContainerApply(ctx, updatedCr.Spec.Driver.InitContainers, &initcontainers[i], cr, matched)
		// mdm-container is exclusive to powerflex driver deamonset, will use the driver image as an init container
		if *initcontainers[i].Name == "mdm-container" {
			// driver minimial manifest may not have common section
			if cr.Spec.Driver.Common != nil {
				if string(cr.Spec.Driver.Common.Image) != "" {
					image := string(cr.Spec.Driver.Common.Image)
					initcontainers[i].Image = &image
				}
			}
			if mdmInitContainerImage != "" {
				initcontainers[i].Image = &mdmInitContainerImage
				recordMatchedContainerImage(&matched, string(*initcontainers[i].Name), mdmInitContainerImage)
				log.Debugw("MDM initcontainer image resolved from ConfigMap",
					"mdmInitContainerImage", mdmInitContainerImage,
				)
			} else if updatedCr.Spec.CustomRegistry != "" {
				resolvedImagePath := operatorutils.ResolveImage(ctx, string(*initcontainers[i].Image), cr)
				initcontainers[i].Image = &resolvedImagePath
				log.Debugw(fmt.Sprintf("custom registry resolved initcontianer MDM image: %s", *initcontainers[i].Image))
			}
		}
		if *initcontainers[i].Name == "sdc" {
			// Checking if sdc initcontainer image is present in config map
			found2 := false
			var sdcImage string
			for k, v := range matched.Images {
				if k == "sdc" {
					sdcImage = v
					found2 = true
					break
				}
			}
			if found2 {
				initcontainers[i].Image = &sdcImage
				recordMatchedContainerImage(&matched, string(*initcontainers[i].Name), sdcImage)
				log.Infow("SDC initcontainer image resolved from ConfigMap",
					"image", sdcImage,
				)
			} else if updatedCr.Spec.CustomRegistry != "" {
				resolvedImagePath := operatorutils.ResolveImage(ctx, string(*initcontainers[i].Image), cr)
				initcontainers[i].Image = &resolvedImagePath
				log.Debugw(fmt.Sprintf("custom registry resolved initcontianer sdc image: %s", *initcontainers[i].Image))
			}
		}
	}

	nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.InitContainers = initcontainers

	// Update volumes
	for i, v := range nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Volumes {
		newV := new(acorev1.VolumeApplyConfiguration)
		if *v.Name == "certs" {
			if cr.Spec.Driver.CSIDriverType == "isilon" || cr.Spec.Driver.CSIDriverType == "powerflex" {
				newV, err = getApplyCertVolume(cr)
			}
			if cr.Spec.Driver.CSIDriverType == "unity" {
				newV, err = getApplyCertVolumeUnity(cr)
			}
			if cr.Spec.Driver.CSIDriverType == "powermax" {
				newV, err = getApplyCertVolumePowermax(cr)
			}
			if cr.Spec.Driver.CSIDriverType == "powerstore" {
				newV, err = getApplyCertVolumePowerstore(cr)
			}
			if err != nil {
				log.Errorw("GetNode apply cert Volume failed", "Error", err.Error())
				return nil, err
			}
			nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Volumes[i] = *newV
		}
		if *v.Name == defaultVolumeConfigName[driverType] && cr.Spec.Driver.AuthSecret != "" {
			nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Volumes[i].Secret.SecretName = &cr.Spec.Driver.AuthSecret
		}

	}

	if operatorutils.SupportsDriverMetrics(cr.Spec.Driver.CSIDriverType) && isDriverMetricsTLSEnabled(cr) {
		metricsTLSVolName := "metrics-tls"
		metricsTLSSecretName := cr.Spec.Driver.Metrics.TLSCertSecret
		dynamicallyAddVolume(
			&nodeYaml.DaemonSetApplyConfig.Spec.Template.Spec.Volumes,
			acorev1.VolumeApplyConfiguration{
				Name: &metricsTLSVolName,
				VolumeSourceApplyConfiguration: acorev1.VolumeSourceApplyConfiguration{
					Secret: &acorev1.SecretVolumeSourceApplyConfiguration{
						SecretName: &metricsTLSSecretName,
					},
				},
			},
		)
	}

	return &nodeYaml, nil
}

// GetConfigMap get configmap
func GetConfigMap(ctx context.Context, cr csmv1.ContainerStorageModule, operatorConfig operatorutils.OperatorConfig, driverName csmv1.DriverType) (*corev1.ConfigMap, error) {
	log := logger.GetLogger(ctx)
	version, err := operatorutils.GetVersion(ctx, &cr, operatorConfig)
	if err != nil {
		return nil, err
	}
	configMapPath := fmt.Sprintf("%s/driverconfig/%s/%s/driver-config-params.yaml", operatorConfig.ConfigDirectory, driverName, version)
	log.Debugw("GetConfigMap", "configMapPath", configMapPath)

	buf, err := os.ReadFile(filepath.Clean(configMapPath))
	if err != nil {
		log.Errorw("GetConfigMap failed", "Error", err.Error())
		return nil, err
	}
	YamlString := operatorutils.ModifyCommonCR(string(buf), cr)

	var configMap corev1.ConfigMap
	var configMapData map[string]string
	err = yaml.Unmarshal([]byte(YamlString), &configMap)
	if err != nil {
		log.Errorw("GetConfigMap yaml marshall failed", "Error", err.Error())
		return nil, err
	}

	cmValue := configMap.Data[ConfigParamsFile]

	if cr.Spec.Driver.Common != nil {
		for _, env := range cr.Spec.Driver.Common.Envs {
			if env.Name == "CSI_LOG_LEVEL" || env.Name == CosiLogLevel {
				cmValue = setConfigParam(cmValue, env.Name, env.Value)
			}
			if env.Name == "CSI_LOG_FORMAT" || env.Name == CosiLogFormat {
				cmValue = setConfigParam(cmValue, env.Name, env.Value)
			}
		}
	}

	if cr.Spec.Driver.CSIDriverType == "powerflex" {
		if cr.Spec.Driver.Common != nil {
			for _, env := range cr.Spec.Driver.Common.Envs {
				if env.Name == "INTERFACE_NAMES" {
					cmValue = setConfigParam(cmValue, "interfaceNames", "")
					for _, v := range strings.Split(env.Value, ",") {
						cmValue += fmt.Sprintf("\n  %s ", v)
					}
				}
			}
		}
	}

	if cr.Spec.Driver.CSIDriverType == csmv1.PowerScale {
		if cr.Spec.Driver.Common != nil {
			for _, env := range cr.Spec.Driver.Common.Envs {
				if env.Name == "AZ_RECONCILE_INTERVAL" {
					cmValue = setConfigParam(cmValue, env.Name, env.Value)
				}
			}
		}
	}

	configMapData = map[string]string{
		"driver-config-params.yaml": cmValue,
	}
	configMap.Data = configMapData

	if cr.Spec.Driver.CSIDriverType == "unity" {
		configMap.Data = ModifyUnityConfigMap(ctx, cr)
	}
	return &configMap, nil
}

// setConfigParam updates or appends a top-level key in driver-config-params.yaml.
//
// Example:
//
//	input:
//	  CSI_LOG_LEVEL: "info"
//	  CSI_LOG_FORMAT: "json"
//
//	update: key=CSI_LOG_FORMAT, value=json
//
//	result:
//	  CSI_LOG_LEVEL: "info"
//	  CSI_LOG_FORMAT: "json"
func setConfigParam(configData, key, value string) string {
	updatedLine := fmt.Sprintf("%s: %s", key, value)
	if configData == "" {
		return updatedLine
	}
	keyPrefix := key + ":"
	lines := strings.Split(configData, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), keyPrefix) {
			continue
		}
		// Replace the existing top-level entry for this key.
		lines[i] = updatedLine
		return strings.Join(lines, "\n")
	}

	// If the key is not already present, append it as a new top-level entry.
	return configData + "\n" + updatedLine
}

// GetCSIDriver get driver
func GetCSIDriver(ctx context.Context, cr csmv1.ContainerStorageModule, operatorConfig operatorutils.OperatorConfig, driverName csmv1.DriverType) (*storagev1.CSIDriver, error) {
	log := logger.GetLogger(ctx)
	version, err := operatorutils.GetVersion(ctx, &cr, operatorConfig)
	if err != nil {
		return nil, err
	}
	configMapPath := fmt.Sprintf("%s/driverconfig/%s/%s/csidriver.yaml", operatorConfig.ConfigDirectory, driverName, version)
	log.Debugw("GetCSIDriver", "configMapPath", configMapPath)
	buf, err := os.ReadFile(filepath.Clean(configMapPath))
	if err != nil {
		log.Errorw("GetCSIDriver failed", "Error", err.Error())
		return nil, err
	}

	var csidriver storagev1.CSIDriver

	YamlString := operatorutils.ModifyCommonCR(string(buf), cr)
	switch cr.Spec.Driver.CSIDriverType {
	case "powerstore":
		YamlString = ModifyPowerstoreCR(YamlString, cr, "CSIDriverSpec")
	case "isilon", "powerscale":
		YamlString = ModifyPowerScaleCR(YamlString, cr, "CSIDriverSpec")
	case "powermax":
		YamlString = ModifyPowermaxCR(YamlString, cr, "CSIDriverSpec")
	case "powerflex":
		YamlString = ModifyPowerflexCR(YamlString, cr, "CSIDriverSpec")
	case "unity":
		YamlString = ModifyUnityCR(YamlString, cr, "CSIDriverSpec")
	}
	err = yaml.Unmarshal([]byte(YamlString), &csidriver)
	if err != nil {
		log.Errorw("GetCSIDriver yaml marshall failed", "Error", err.Error())
		return nil, err
	}
	// overriding default FSGroupPolicy if this was provided in manifest
	if cr.Spec.Driver.CSIDriverSpec != nil && cr.Spec.Driver.CSIDriverSpec.FSGroupPolicy != "" {
		fsGroupPolicy := storagev1.NoneFSGroupPolicy
		switch cr.Spec.Driver.CSIDriverSpec.FSGroupPolicy {
		case "ReadWriteOnceWithFSType":
			fsGroupPolicy = storagev1.ReadWriteOnceWithFSTypeFSGroupPolicy
		case "File":
			fsGroupPolicy = storagev1.FileFSGroupPolicy
		}
		csidriver.Spec.FSGroupPolicy = &fsGroupPolicy
		log.Debugw("GetCSIDriver", "fsGroupPolicy", fsGroupPolicy)
	}

	return &csidriver, nil
}

func GetDriverCommonEnv(cr csmv1.ContainerStorageModule, envName, defaultValue string) string {
	commonEnvs := defaultValue

	if cr.Spec.Driver.Common != nil {
		for _, env := range cr.Spec.Driver.Common.Envs {
			if env.Name == envName && env.Value != "" {
				commonEnvs = env.Value
				break
			}
		}
	}

	return commonEnvs
}
