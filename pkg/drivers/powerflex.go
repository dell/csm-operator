//  Copyright © 2022 Dell Inc. or its subsidiaries. All Rights Reserved.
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

package drivers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/constants"
	"github.com/dell/csm-operator/pkg/logger"
	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	v1 "k8s.io/client-go/applyconfigurations/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const (
	// PowerFlexPluginIdentifier -
	PowerFlexPluginIdentifier = "powerflex"

	// PowerFlexConfigParamsVolumeMount -
	PowerFlexConfigParamsVolumeMount = "vxflexos-config-params"

	// PowerFlexNVMeCLIVolume - node volume exposing the host directory of X_CSI_NVME_CLI_PATH
	PowerFlexNVMeCLIVolume = "nvmeconfigpath"

	// PowerFlexConfigVolumeMount -
	PowerFlexConfigVolumeMount = "vxflexos-config"

	// CsiSdcEnabled - Flag to enable/disable SDC
	CsiSdcEnabled = "<X_CSI_SDC_ENABLED>"

	// CsiApproveSdcEnabled - Flag to enable/disable SDC approval
	CsiApproveSdcEnabled = "<X_CSI_APPROVE_SDC_ENABLED>"

	// CsiRenameSdcEnabled - Flag to enable/disable rename of SDC
	CsiRenameSdcEnabled = "<X_CSI_RENAME_SDC_ENABLED>"

	// CsiPrefixRenameSdc - String to rename SDC
	CsiPrefixRenameSdc = "<X_CSI_RENAME_SDC_PREFIX>"

	// CsiTrimSdcNameEnabled - Flag to enable/disable truncation of SDC name to 31 chars
	CsiTrimSdcNameEnabled = "<X_CSI_TRIM_SDC_NAME_ENABLED>"

	// CsiVxflexosMaxVolumesPerNode - Max volumes that the controller could schedule on a node
	CsiVxflexosMaxVolumesPerNode = "<X_CSI_MAX_VOLUMES_PER_NODE>"

	// CsiVxflexosQuotaEnabled - Flag to enable/disable setting of quota for NFS volumes
	CsiVxflexosQuotaEnabled = "<X_CSI_QUOTA_ENABLED>"

	// CsiPowerflexExternalAccess -  External Access flag
	CsiPowerflexExternalAccess = "<X_CSI_POWERFLEX_EXTERNAL_ACCESS>"

	// ScaleioBinPath - name of volume that is mounted by the CSI plugin when not running on OCP
	ScaleioBinPath = "scaleio-path-bin"

	// SftpKeys - name of volume that is mounted for sftp
	SftpKeys = "sftp-keys"

	// PowerFlexDebug - will be used to control the GOSCALEIO_DEBUG variable
	PowerFlexDebug string = "<GOSCALEIO_DEBUG>"

	// PowerFlexShowHTTP - will be used to control the GOSCALEIO_SHOWHTTP variable
	PowerFlexShowHTTP string = "<GOSCALEIO_SHOWHTTP>"

	// PowerFlexSftpRepoAddress - will be used to control the X_CSI_SFTP_REPO_ADDRESS variable
	PowerFlexSftpRepoAddress string = "<X_CSI_SFTP_REPO_ADDRESS>"

	// PowerFlexSftpRepoUser - will be used to control the X_CSI_SFTP_REPO_USER variable
	PowerFlexSftpRepoUser string = "<X_CSI_SFTP_REPO_USER>"

	// PowerFlexSdcRepoEnabled - will be used to control the X_CSI_SDC_SFTP_REPO_ENABLED variable
	PowerFlexSdcRepoEnabled string = "<X_CSI_SDC_SFTP_REPO_ENABLED>"

	// PowerFlexProbeTimeout - will be used to control the X_CSI_PROBE_TIMEOUT variable
	PowerFlexProbeTimeout string = "<X_CSI_PROBE_TIMEOUT>"

	PowerFlexAuthType string = "<X_CSI_AUTH_TYPE>"

	// CsiGatewayMonitoringEnabled - enables PowerFlex Gateway health monitoring
	CsiGatewayMonitoringEnabled = "<X_CSI_GATEWAY_MONITORING_ENABLED>"

	// CsiGatewayMonitoringLeaderElection - enables leader election for gateway monitoring
	CsiGatewayMonitoringLeaderElection = "<X_CSI_GATEWAY_MONITORING_LEADER_ELECTION_ENABLED>"

	// CsiGatewayMonitoringPollInterval - poll interval for gateway monitoring
	CsiGatewayMonitoringPollInterval = "<X_CSI_GATEWAY_MONITORING_POLL_INTERVAL>"

	// PowerFlexHostDrvCfgPath - will be used to control the HOST_DRV_CFG_PATH variable for SDC configuration
	PowerFlexHostDrvCfgPath string = "<X_CSI_HOST_DRV_CFG_PATH>"

	// Default Value for SDC drv_cfg path
	SdcDrvCfgPath = "/opt/emc/scaleio/sdc/bin"
)

// PrecheckPowerFlex do input validation
func PrecheckPowerFlex(ctx context.Context, cr *csmv1.ContainerStorageModule, operatorConfig operatorutils.OperatorConfig, ct client.Client) error {
	log := logger.GetLogger(ctx)

	const (
		Authorization csmv1.ModuleType = "authorization"
		Replication   csmv1.ModuleType = "replication"
	)

	// Check if both Authorization and Replication modules are enabled
	authEnabled := isModuleEnabled(cr.Spec.Modules, Authorization)
	replEnabled := isModuleEnabled(cr.Spec.Modules, Replication)

	if authEnabled && replEnabled {
		prefix := getVolumeNamePrefix(cr.Spec.Driver.SideCars)
		if len(prefix) > 5 {
			log.Errorw("PreCheckPowerFlex failed: Volume name prefix too long", "prefix", prefix)
			return fmt.Errorf("volume name prefix '%s' cannot exceed 5 characters when both Authorization and Replication modules are enabled", prefix)
		}
	}

	version, err := operatorutils.GetVersion(ctx, cr, operatorConfig)
	if err != nil {
		return err
	}
	// Check if driver version is supported by doing a stat on a config file
	configFilePath := fmt.Sprintf("%s/driverconfig/%s/%s/driver-config-params.yaml", operatorConfig.ConfigDirectory, csmv1.PowerFlex, version)
	if _, err := os.Stat(configFilePath); os.IsNotExist(err) {
		log.Errorw("PreCheckPowerFlex failed in version check", "Error", err.Error())
		return fmt.Errorf("%s %s not supported", csmv1.PowerFlexName, version)
	}

	// Check if MDM is set in the secret (required for all versions when SDC is enabled)
	sdcEnabled := true
	if cr.Spec.Driver.Node != nil {
		for _, env := range cr.Spec.Driver.Node.Envs {
			if env.Name == "X_CSI_SDC_ENABLED" && env.Value == "false" {
				sdcEnabled = false
				break
			}
		}
	}
	if sdcEnabled {
		mdmVal, err := GetMDMFromSecret(ctx, cr, ct)
		if err != nil {
			return err
		}
		if mdmVal == "" {
			secretName := cr.Name + "-config"
			return fmt.Errorf("precheck: no MDM addresses found in secret [%s]; ensure the 'mdm' field is set for each array entry in the config data", secretName)
		}
	}

	// Check that the metrics TLS cert secret exists when provided
	if isDriverMetricsTLSEnabled(*cr) {
		found := &corev1.Secret{}
		secretName := cr.Spec.Driver.Metrics.TLSCertSecret
		err := ct.Get(ctx, types.NamespacedName{Name: secretName, Namespace: cr.GetNamespace()}, found)
		if err != nil {
			log.Error(err, "Failed query for secret", secretName, "Namespace", cr.Namespace)
			if errors.IsNotFound(err) {
				return fmt.Errorf("failed to find secret %s", secretName)
			}
		}
	}

	return nil
}

// isModuleEnabled checks if a module is enabled in the list
func isModuleEnabled(modules []csmv1.Module, name csmv1.ModuleType) bool {
	for _, m := range modules {
		if m.Name == name && m.Enabled {
			return true
		}
	}
	return false
}

// getVolumeNamePrefix extracts the volume name prefix from the provisioner sidecar args
func getVolumeNamePrefix(sideCars []csmv1.ContainerTemplate) string {
	for _, sc := range sideCars {
		if sc.Name == "provisioner" {
			for _, arg := range sc.Args {
				if strings.HasPrefix(arg, "--volume-name-prefix=") {
					return strings.TrimPrefix(arg, "--volume-name-prefix=")
				}
			}
		}
	}
	return ""
}

func SetSDCinitContainers(ctx context.Context, cr csmv1.ContainerStorageModule, ct client.Client) (csmv1.ContainerStorageModule, error) {
	log := logger.GetLogger(ctx)

	// Check if SDC is enabled
	sdcEnabled := true
	if cr.Spec.Driver.Node != nil {
		for _, env := range cr.Spec.Driver.Node.Envs {
			if env.Name == "X_CSI_SDC_ENABLED" && env.Value == "false" {
				sdcEnabled = false
				break
			}
		}
	}

	// Get HOST_DRV_CFG_PATH from CR's SDC initContainer
	hostDrvCfgPath := GetHostDrvCfgPath(cr)

	// Check if this is v1.18.0+ (CSM v2.18.0+) where MDM is no longer injected as env var
	// For older versions, we maintain backward compatibility by keeping MDM injection
	skipMDMInjection := false
	if cr.Spec.Version != "" {
		// v1.18.0 is the first version where MDM is conveyed via mdm-container (ECS01-634)
		isV118OrLater, err := operatorutils.MinVersionCheck("v1.18.0", cr.Spec.Version)
		if err == nil && isV118OrLater {
			skipMDMInjection = true
		}
	}

	// Get MDM from secret for backward compatibility with older versions
	var mdmVar string
	if !skipMDMInjection {
		var err error
		mdmVar, err = GetMDMFromSecret(ctx, &cr, ct)
		if err != nil {
			log.Warnw("Failed to get MDM from secret in SetSDCinitContainers", "error", err)
		}
	}

	var newInitContainers []csmv1.ContainerTemplate
	for _, initcontainer := range cr.Spec.Driver.InitContainers {
		if initcontainer.Name == "sdc" && sdcEnabled {
			if skipMDMInjection {
				// v1.18.0+: Filter out MDM env var if present (ECS01-634)
				// MDM is conveyed via /data/node_mdms.txt written by mdm-container
				var filteredEnvs []corev1.EnvVar
				for _, env := range initcontainer.Envs {
					if env.Name != "MDM" {
						filteredEnvs = append(filteredEnvs, env)
					}
				}
				initcontainer.Envs = filteredEnvs
			} else {
				// Pre-v1.18.0: Maintain backward compatibility - inject MDM from secret
				mdmUpdated := false
				for i, env := range initcontainer.Envs {
					if env.Name == "MDM" {
						initcontainer.Envs[i].Value = mdmVar
						mdmUpdated = true
						break
					}
				}
				if !mdmUpdated && mdmVar != "" {
					initcontainer.Envs = append(initcontainer.Envs, corev1.EnvVar{
						Name:  "MDM",
						Value: mdmVar,
					})
				}
			}

			// Update HOST_DRV_CFG_PATH env variable if already set by user
			for i, env := range initcontainer.Envs {
				if env.Name == "HOST_DRV_CFG_PATH" {
					initcontainer.Envs[i].Value = hostDrvCfgPath
					break
				}
			}
		}
		newInitContainers = append(newInitContainers, initcontainer)
	}

	// If there are no init containers and SDC is enabled, add a default sdc init container
	if len(newInitContainers) == 0 && sdcEnabled {
		envs := []corev1.EnvVar{
			{Name: "HOST_DRV_CFG_PATH", Value: hostDrvCfgPath},
		}
		// For pre-v1.18.0, also add MDM env var
		if !skipMDMInjection && mdmVar != "" {
			envs = append([]corev1.EnvVar{{Name: "MDM", Value: mdmVar}}, envs...)
		}
		newInitContainers = append(newInitContainers, csmv1.ContainerTemplate{
			Name: "sdc",
			Envs: envs,
		})
	}
	cr.Spec.Driver.InitContainers = newInitContainers

	// Handle sdc-monitor sidecar
	var newSideCars []csmv1.ContainerTemplate
	for _, sidecar := range cr.Spec.Driver.SideCars {
		if sidecar.Name == "sdc-monitor" {
			if skipMDMInjection {
				// v1.18.0+: Filter out MDM env var if present (ECS01-634)
				var filteredEnvs []corev1.EnvVar
				for _, env := range sidecar.Envs {
					if env.Name != "MDM" {
						filteredEnvs = append(filteredEnvs, env)
					}
				}
				sidecar.Envs = filteredEnvs
			} else {
				// Pre-v1.18.0: Maintain backward compatibility - inject MDM from secret
				mdmUpdated := false
				for i, env := range sidecar.Envs {
					if env.Name == "MDM" {
						sidecar.Envs[i].Value = mdmVar
						mdmUpdated = true
						break
					}
				}
				if !mdmUpdated && mdmVar != "" {
					sidecar.Envs = append(sidecar.Envs, corev1.EnvVar{
						Name:  "MDM",
						Value: mdmVar,
					})
				}
			}
		}
		newSideCars = append(newSideCars, sidecar)
	}

	// For pre-v1.18.0: If no sidecars are present, add sdc-monitor with MDM
	if !skipMDMInjection && len(cr.Spec.Driver.SideCars) == 0 && mdmVar != "" {
		newSideCars = []csmv1.ContainerTemplate{
			{
				Name: "sdc-monitor",
				Envs: []corev1.EnvVar{{Name: "MDM", Value: mdmVar}},
			},
		}
	}
	cr.Spec.Driver.SideCars = newSideCars

	return cr, nil
}

// GetMDMFromSecret - Get MDM value from secret
func GetMDMFromSecret(ctx context.Context, cr *csmv1.ContainerStorageModule, ct client.Client) (string, error) {
	log := logger.GetLogger(ctx)
	secretName := cr.Name + "-config"
	credSecret, err := operatorutils.GetSecret(ctx, secretName, cr.GetNamespace(), ct)
	if err != nil {
		return "", fmt.Errorf("reading secret [%s] error [%s]", secretName, err)
	}

	type StorageArrayConfig struct {
		Username                  string `json:"username"`
		Password                  string `json:"password"` //gosec:disable G117
		SystemID                  string `json:"systemId"`
		Endpoint                  string `json:"endpoint"`
		SkipCertificateValidation bool   `json:"skipCertificateValidation,omitempty"`
		AllSystemNames            string `json:"allSystemNames"`
		IsDefault                 bool   `json:"isDefault,omitempty"`
		MDM                       string `json:"mdm"`
	}

	data := credSecret.Data
	configBytes := data["config"]
	mdmVal := ""
	mdmFin := ""
	ismdmip := false

	if string(configBytes) != "" {
		yamlConfig := make([]StorageArrayConfig, 0)
		configs, err := yaml.JSONToYAML(configBytes)
		if err != nil {
			return "", fmt.Errorf("unable to parse multi-array configuration[%v]", err)
		}
		// Not checking the return value here because any invalid yaml would already be detected by the JSONToYAML function above
		_ = yaml.Unmarshal(configs, &yamlConfig)

		var noOfDefaultArrays int
		tempMapToFindDuplicates := make(map[string]interface{}, 0)
		for i, config := range yamlConfig {
			if config.SystemID == "" {
				return "", fmt.Errorf("invalid value for SystemID at index [%d]", i)
			}
			if config.Username == "" {
				return "", fmt.Errorf("invalid value for Username at index [%d]", i)
			}
			if config.Password == "" {
				return "", fmt.Errorf("invalid value for Password at index [%d]", i)
			}
			if config.Endpoint == "" {
				return "", fmt.Errorf("invalid value for RestGateway at index [%d]", i)
			}
			if config.MDM != "" {
				mdmFin, ismdmip = ValidateIPAddress(config.MDM)
				if !ismdmip {
					return "", fmt.Errorf("Invalid MDM value. Ip address should be numeric and comma separated without space")
				}
				if i == 0 {
					mdmVal += mdmFin
				} else {
					mdmVal += "&" + mdmFin
				}
			}
			if config.AllSystemNames != "" {
				names := strings.Split(config.AllSystemNames, ",")
				log.Info("For systemID %s configured System Names found %#v ", config.SystemID, names)
			}

			if _, ok := tempMapToFindDuplicates[config.SystemID]; ok {
				return "", fmt.Errorf("Duplicate SystemID [%s] found in storageArrayList parameter", config.SystemID)
			}
			tempMapToFindDuplicates[config.SystemID] = nil

			if config.IsDefault {
				noOfDefaultArrays++
			}

			if noOfDefaultArrays > 1 {
				return "", fmt.Errorf("'isDefaultArray' parameter located in multiple places SystemID: %s. 'isDefaultArray' parameter should present only once in the storageArrayList", config.SystemID)
			}
		}
	} else {
		return "", fmt.Errorf("Arrays details are not provided in vxflexos-config secret")
	}
	return mdmVal, nil
}

// ValidateIPAddress validates that a proper set of IPs has been provided
func ValidateIPAddress(ipAdd string) (string, bool) {
	trimIP := strings.Split(ipAdd, ",")
	if len(trimIP) < 1 {
		return "", false
	}
	validIPs := make([]string, 0, len(trimIP))
	for i := range trimIP {
		trimIP[i] = strings.TrimSpace(trimIP[i])
		istrueip := IsIpv4Regex(trimIP[i])
		if istrueip {
			validIPs = append(validIPs, trimIP[i])
		} else {
			return "", false
		}
	}
	return strings.Join(validIPs, ","), true
}

var ipRegex, _ = regexp.Compile(`^(([0-9]|[1-9][0-9]|1[0-9]{2}|2[0-4][0-9]|25[0-5])\.){3}([0-9]|[1-9][0-9]|1[0-9]{2}|2[0-4][0-9]|25[0-5])$`)

// IsIpv4Regex - Matches Ipaddress with regex and returns error if the Ip Address doesn't match regex
func IsIpv4Regex(ipAddress string) bool {
	return ipRegex.MatchString(ipAddress)
}

// GetHostDrvCfgPath - Get HOST_DRV_CFG_PATH from CR's SDC initContainer
// Returns the configured path from the CR or the default path if not configured
func GetHostDrvCfgPath(cr csmv1.ContainerStorageModule) string {
	// Get HOST_DRV_CFG_PATH from SDC initContainer (always provided in CR)
	for _, initContainer := range cr.Spec.Driver.InitContainers {
		if initContainer.Name == "sdc" {
			for _, env := range initContainer.Envs {
				if env.Name == "HOST_DRV_CFG_PATH" && env.Value != "" {
					return env.Value
				}
			}
		}
	}
	// Default value if not configured
	return SdcDrvCfgPath
}

// GetNVMeCLIHostDir returns the host directory of X_CSI_NVME_CLI_PATH from spec.driver.node.envs,
// or "" when unset, not absolute, directly under the host root (never host-mountable; rejected
// by ValidateNVMeCLIPath), or already covered by the default sbin mounts.
func GetNVMeCLIHostDir(cr csmv1.ContainerStorageModule) string {
	if cr.Spec.Driver.Node == nil {
		return ""
	}
	nvmeCLIPath := ""
	for _, env := range cr.Spec.Driver.Node.Envs {
		if env.Name == CsiNVMeCLIPath {
			nvmeCLIPath = env.Value
		}
	}
	nvmeCLIPath = strings.TrimSpace(nvmeCLIPath)
	if nvmeCLIPath == "" || !filepath.IsAbs(nvmeCLIPath) {
		return ""
	}
	switch nvmeCLIHostDir := filepath.Dir(filepath.Clean(nvmeCLIPath)); nvmeCLIHostDir {
	case "/", "/sbin", "/usr/sbin", "/usr/local/sbin":
		return ""
	default:
		return nvmeCLIHostDir
	}
}

// ModifyPowerflexCR - Set environment variables provided in CR
func ModifyPowerflexCR(yamlString string, cr csmv1.ContainerStorageModule, fileType string) string {
	sdcEnabled := "true"
	approveSdcEnabled := ""
	renameSdcEnabled := ""
	renameSdcPrefix := ""
	trimSdcNameEnabled := ""
	maxVolumesPerNode := ""
	storageCapacity := "false"
	enableQuota := ""
	powerflexExternalAccess := ""
	healthMonitorController := "false"
	healthMonitorNode := "false"
	debug := "false"
	showHTTP := "false"
	sftpRepoAddress := "sftp://0.0.0.0"
	sftpRepoUser := ""
	sftpEnabled := ""
	hostDrvCfgPath := GetHostDrvCfgPath(cr)
	probeTimeout := "10s"
	authType := ""

	if cr.Spec.Driver.Common != nil {
		for _, env := range cr.Spec.Driver.Common.Envs {
			if env.Name == "GOSCALEIO_DEBUG" {
				debug = env.Value
			}
			if env.Name == "GOSCALEIO_SHOWHTTP" {
				showHTTP = env.Value
			}
			if env.Name == "X_CSI_PROBE_TIMEOUT" {
				probeTimeout = env.Value
			}
			if env.Name == "X_CSI_AUTH_TYPE" {
				authType = env.Value
			}
		}
	}

	fsckEnabled := GetDriverCommonEnv(cr, CsiFsCheckEnabled, "false")
	fsckMode := GetDriverCommonEnv(cr, CsiFsCheckMode, "checkOnly")

	spaceReclamationEnabled := GetDriverCommonEnv(cr, CsiSpaceReclamationEnabled, "false")
	spaceReclamationSchedule := GetDriverCommonEnv(cr, CsiSpaceReclamationSchedule, "")
	spaceReclamationMaxConcurrent := GetDriverCommonEnv(cr, CsiSpaceReclamationMaxConcurrent, "")
	spaceReclamationTimeOut := GetDriverCommonEnv(cr, CsiSpaceReclamationTimeOut, "")

	// Metrics configuration
	metricsEnabled := "false"
	metricsPort := "9090"
	metricsTLSCertFile := ""
	metricsTLSKeyFile := ""
	gwMonitoringEnabled := "false"
	gwMonitoringLeaderElection := "true"
	gwMonitoringPollInterval := "30s"
	if cr.Spec.Driver.Metrics != nil {
		if cr.Spec.Driver.Metrics.Enabled {
			metricsEnabled = "true"
		}
		if cr.Spec.Driver.Metrics.Port != 0 {
			metricsPort = fmt.Sprintf("%d", cr.Spec.Driver.Metrics.Port)
		}
		// TLS configuration
		if isDriverMetricsTLSEnabled(cr) {
			metricsTLSCertFile = "/etc/metrics-tls/tls.crt"
			metricsTLSKeyFile = "/etc/metrics-tls/tls.key"
		}
		// Gateway monitoring (PowerFlex specific)
		if cr.Spec.Driver.Metrics.GatewayMonitoring != nil {
			gm := cr.Spec.Driver.Metrics.GatewayMonitoring
			if cr.Spec.Driver.Metrics.Enabled && gm.Enabled {
				gwMonitoringEnabled = "true"
			}
			if gm.LeaderElectionEnabled != nil && !*gm.LeaderElectionEnabled {
				gwMonitoringLeaderElection = "false"
			}
			if gm.PollInterval != "" {
				gwMonitoringPollInterval = gm.PollInterval
			}
		}
	}

	// nolint:gosec
	switch fileType {
	case "Controller":
		if cr.Spec.Driver.Controller != nil {
			for _, env := range cr.Spec.Driver.Controller.Envs {
				if env.Name == "X_CSI_POWERFLEX_EXTERNAL_ACCESS" {
					powerflexExternalAccess = env.Value
				}
				if env.Name == "X_CSI_HEALTH_MONITOR_ENABLED" {
					healthMonitorController = env.Value
				}
			}
		}
		yamlString = strings.ReplaceAll(yamlString, CsiHealthMonitorEnabled, healthMonitorController)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerflexExternalAccess, powerflexExternalAccess)
		yamlString = strings.ReplaceAll(yamlString, CSMNameSpace, cr.Namespace)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexDebug, debug)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexShowHTTP, showHTTP)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexProbeTimeout, probeTimeout)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexAuthType, authType)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsEnabled, metricsEnabled)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsPort, metricsPort)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSCertFile, metricsTLSCertFile)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSKeyFile, metricsTLSKeyFile)
		yamlString = strings.ReplaceAll(yamlString, CsiGatewayMonitoringEnabled, gwMonitoringEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiGatewayMonitoringLeaderElection, gwMonitoringLeaderElection)
		yamlString = strings.ReplaceAll(yamlString, CsiGatewayMonitoringPollInterval, gwMonitoringPollInterval)

	case "Node":
		if cr.Spec.Driver.Node != nil {
			for _, env := range cr.Spec.Driver.Node.Envs {
				if env.Name == "X_CSI_SDC_ENABLED" {
					sdcEnabled = env.Value
				}
				if env.Name == "X_CSI_APPROVE_SDC_ENABLED" {
					approveSdcEnabled = env.Value
				}
				if env.Name == "X_CSI_RENAME_SDC_ENABLED" {
					renameSdcEnabled = env.Value
				}
				if env.Name == "X_CSI_RENAME_SDC_PREFIX" {
					renameSdcPrefix = env.Value
				}
				if env.Name == "X_CSI_TRIM_SDC_NAME_ENABLED" {
					trimSdcNameEnabled = env.Value
				}
				if env.Name == "X_CSI_MAX_VOLUMES_PER_NODE" {
					maxVolumesPerNode = env.Value
				}
				if env.Name == "X_CSI_HEALTH_MONITOR_ENABLED" {
					healthMonitorNode = env.Value
				}
				if env.Name == "REPO_ADDRESS" {
					sftpRepoAddress = env.Value
				}
				if env.Name == "REPO_USER" {
					sftpRepoUser = env.Value
				}
				if env.Name == "X_CSI_SDC_SFTP_REPO_ENABLED" {
					sftpEnabled = env.Value
				}
			}
		}
		yamlString = strings.ReplaceAll(yamlString, CsiSdcEnabled, sdcEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiApproveSdcEnabled, approveSdcEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiRenameSdcEnabled, renameSdcEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiPrefixRenameSdc, renameSdcPrefix)
		yamlString = strings.ReplaceAll(yamlString, CsiTrimSdcNameEnabled, trimSdcNameEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiVxflexosMaxVolumesPerNode, maxVolumesPerNode)
		yamlString = strings.ReplaceAll(yamlString, CsiHealthMonitorEnabled, healthMonitorNode)
		yamlString = strings.ReplaceAll(yamlString, CSMNameSpace, cr.Namespace)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexDebug, debug)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexShowHTTP, showHTTP)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexSftpRepoAddress, sftpRepoAddress)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexSftpRepoUser, sftpRepoUser)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexSdcRepoEnabled, sftpEnabled)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexHostDrvCfgPath, hostDrvCfgPath)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexProbeTimeout, probeTimeout)
		yamlString = strings.ReplaceAll(yamlString, PowerFlexAuthType, authType)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsEnabled, metricsEnabled)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsPort, metricsPort)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSCertFile, metricsTLSCertFile)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSKeyFile, metricsTLSKeyFile)

		yamlString = SubstituteEnvVar(yamlString, CsiFsCheckEnabled, fsckEnabled)
		yamlString = SubstituteEnvVar(yamlString, CsiFsCheckMode, fsckMode)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationEnabled, spaceReclamationEnabled)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationSchedule, spaceReclamationSchedule)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationMaxConcurrent, spaceReclamationMaxConcurrent)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationTimeOut, spaceReclamationTimeOut)
		yamlString = SubstituteEnvVar(yamlString, CsiNVMeCLIPath, GetNVMeCLIHostDir(cr))

	case "CSIDriverSpec":
		if cr.Spec.Driver.CSIDriverSpec != nil && cr.Spec.Driver.CSIDriverSpec.StorageCapacity != nil && *cr.Spec.Driver.CSIDriverSpec.StorageCapacity {
			storageCapacity = "true"
		}
		yamlString = strings.ReplaceAll(yamlString, CsiStorageCapacityEnabled, storageCapacity)
		yamlString = strings.ReplaceAll(yamlString, CsiVxflexosQuotaEnabled, enableQuota)
	}
	return yamlString
}

// ValidateZones - zone validation for topology aware clusters
func ValidateZones(ctx context.Context, cr *csmv1.ContainerStorageModule, ct client.Client) error {
	secretName := cr.Name + "-config"
	err := ValidateZonesInSecret(ctx, ct, cr.Namespace, secretName)
	return err
}

// ValidateZonesInSecret - inspects incoming secret for zone validity
func ValidateZonesInSecret(ctx context.Context, kube client.Client, namespace string, secret string) error {
	log := logger.GetLogger(ctx)

	arraySecret, err := operatorutils.GetSecret(ctx, secret, namespace, kube)
	if err != nil {
		return fmt.Errorf("reading secret [%s] error %v", secret, err)
	}

	type Zone struct {
		Name     string `json:"name,omitempty"`
		LabelKey string `json:"labelKey,omitempty"`
	}

	type StorageArrayConfig struct {
		SystemID string `json:"systemID"`
		Zone     Zone   `json:"zone,omitempty"`
	}

	data := arraySecret.Data
	configBytes := data["config"]

	if string(configBytes) != "" {
		yamlConfig := make([]StorageArrayConfig, 0)
		configs, err := yaml.JSONToYAML(configBytes)
		if err != nil {
			return fmt.Errorf("malformed json in array secret - unable to parse multi-array configuration %v", err)
		}
		err = yaml.Unmarshal(configs, &yamlConfig)
		if err != nil {
			return fmt.Errorf("unable to unmarshal array secret %v", err)
		}

		var labelKey string
		var numArrays, numArraysWithZone int
		numArrays = len(yamlConfig)
		for _, configParam := range yamlConfig {
			if configParam.SystemID == "" {
				return fmt.Errorf("invalid value for SystemID")
			}
			if reflect.DeepEqual(configParam.Zone, Zone{}) {
				log.Infof("Zone is not specified for SystemID: %s", configParam.SystemID)
			} else {
				log.Infof("Zone is specified for SystemID: %s", configParam.SystemID)
				if configParam.Zone.LabelKey == "" {
					return fmt.Errorf("zone LabelKey is empty or not specified for SystemID: %s",
						configParam.SystemID)
				}

				if labelKey == "" {
					labelKey = configParam.Zone.LabelKey
				} else {
					if labelKey != configParam.Zone.LabelKey {
						return fmt.Errorf("labelKey is not consistent across all arrays in secret")
					}
				}

				if configParam.Zone.Name == "" {
					return fmt.Errorf("zone name is empty or not specified for SystemID: %s",
						configParam.SystemID)
				}
				numArraysWithZone++
			}
		}

		log.Infof("found %d arrays zoning on %d", numArrays, numArraysWithZone)
		if numArraysWithZone > 0 && numArrays != numArraysWithZone {
			return fmt.Errorf("not all arrays have zoning configured. Check the array info secret, zone key should be the same for all arrays")
		} else if numArraysWithZone == 0 {
			log.Info("Zoning information not found in the array secret. Continue with topology-unaware driver installation mode")
		}
	} else {
		return fmt.Errorf("array details are not provided in secret")
	}

	return nil
}

func RemoveVolume(configuration *v1.DaemonSetApplyConfiguration, volumeName string) error {
	if configuration == nil {
		return fmt.Errorf("RemoveVolume called with a nil daemonset")
	}
	podTemplate := configuration.Spec.Template
	for i, vol := range podTemplate.Spec.Volumes {
		if vol.Name != nil && *vol.Name == volumeName {
			podTemplate.Spec.Volumes = append(podTemplate.Spec.Volumes[0:i], podTemplate.Spec.Volumes[i+1:]...)
			break
		}
	}
	for c := range podTemplate.Spec.Containers {
		for i, volMount := range podTemplate.Spec.Containers[c].VolumeMounts {
			if volMount.Name != nil && *volMount.Name == volumeName {
				podTemplate.Spec.Containers[c].VolumeMounts = append(podTemplate.Spec.Containers[c].VolumeMounts[0:i], podTemplate.Spec.Containers[c].VolumeMounts[i+1:]...)
				return nil
			}
		}
	}
	return nil
}

func RemoveInitVolume(configuration *v1.DaemonSetApplyConfiguration, volumeName string) error {
	if configuration == nil {
		return fmt.Errorf("RemoveInitVolume called with a nil daemonset")
	}
	podTemplate := configuration.Spec.Template
	for i, vol := range podTemplate.Spec.Volumes {
		if vol.Name != nil && *vol.Name == volumeName {
			podTemplate.Spec.Volumes = append(podTemplate.Spec.Volumes[0:i], podTemplate.Spec.Volumes[i+1:]...)
			break
		}
	}
	for c := range podTemplate.Spec.InitContainers {
		for i, volMount := range podTemplate.Spec.InitContainers[c].VolumeMounts {
			if volMount.Name != nil && *volMount.Name == volumeName {
				podTemplate.Spec.InitContainers[c].VolumeMounts = append(podTemplate.Spec.InitContainers[c].VolumeMounts[0:i], podTemplate.Spec.InitContainers[c].VolumeMounts[i+1:]...)
				return nil
			}
		}
	}
	return nil
}
