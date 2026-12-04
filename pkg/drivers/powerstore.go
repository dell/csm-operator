//  Copyright © 2023-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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
	"strconv"
	"strings"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/constants"
	"github.com/dell/csm-operator/pkg/logger"
	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	acorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// PowerStorePluginIdentifier -
	PowerStorePluginIdentifier = "powerstore"

	// PowerStoreConfigParamsVolumeMount -
	PowerStoreConfigParamsVolumeMount = "powerstore-config-params"

	// PowerStoreConfigVolumeMount -
	PowerStoreConfigVolumeMount = "powerstore-config"

	// CsiPowerstoreNodeNamePrefix - Node Name Prefix
	CsiPowerstoreNodeNamePrefix = "<X_CSI_POWERSTORE_NODE_NAME_PREFIX>"

	// CsiPowerstoreMaxVolumesPerNode - Maximum Volumes Per Node
	CsiPowerstoreMaxVolumesPerNode = "<X_CSI_POWERSTORE_MAX_VOLUMES_PER_NODE>"

	// VolumeDisconnectMaxRetries - Maximum number of retry attempts for volume disconnection
	VolumeDisconnectMaxRetries = "<X_CSI_VOLUME_DISCONNECT_MAX_RETRIES>"

	// VolumeDisconnectRetryInterval - Wait time between volume disconnection retries
	VolumeDisconnectRetryInterval = "<X_CSI_VOLUME_DISCONNECT_RETRY_INTERVAL>"

	// VolumeDisconnectTimeoutSeconds - Timeout duration for each volume disconnection attempt
	VolumeDisconnectTimeoutSeconds = "<X_CSI_VOLUME_DISCONNECT_TIMEOUT_SECONDS>"

	// CsiFcPortFilterFilePath - Fc Port Filter File Path
	CsiFcPortFilterFilePath = "<X_CSI_FC_PORTS_FILTER_FILE_PATH>"

	// CsiNfsAcls - variable setting the permissions on NFS mount directory
	CsiNfsAcls = "<X_CSI_NFS_ACLS>"

	// CsiHealthMonitorEnabled - health monitor flag
	CsiHealthMonitorEnabled = "<X_CSI_HEALTH_MONITOR_ENABLED>"

	// CsiPowerstoreEnableChap -  CHAP flag
	CsiPowerstoreEnableChap = "<X_CSI_POWERSTORE_ENABLE_CHAP>"

	// CsiPowerstoreExternalAccess -  External Access flag
	CsiPowerstoreExternalAccess = "<X_CSI_POWERSTORE_EXTERNAL_ACCESS>"

	// CsiPowerstoreExclusiveAccess -  Exclusive Access flag
	CsiPowerstoreExclusiveAccess = "<X_CSI_POWERSTORE_EXCLUSIVE_ACCESS>"

	// CsiPowerstoreNfsAutoSelect -  NFS Auto Select flag
	CsiPowerstoreNfsAutoSelect = "<X_CSI_POWERSTORE_NFS_AUTO_SELECT>"

	// CsiPowerstoreZoneTopologyKey - zone topology key used for dedicated-system zone provisioning
	CsiPowerstoreZoneTopologyKey = "<X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY>"

	// CsiCapacityPollInterval - interval for zone-pool capacity background poll (FR-3 / DEP-A)
	CsiCapacityPollInterval = "<X_CSI_CAPACITY_POLL_INTERVAL>"

	// CsiStorageCapacityEnabled - Storage capacity flag
	CsiStorageCapacityEnabled = "<X_CSI_STORAGE_CAPACITY_ENABLED>"

	// PowerStoreDebug - will be used to control the GOPOWERSTORE_DEBUG variable
	PowerStoreDebug string = "<GOPOWERSTORE_DEBUG>"

	// CSMAuthEnabled - CSI Volume name Prefix
	CSMAuthEnabled string = "<X_CSM_AUTH_ENABLED>"

	// PowerStoreAPITimeout - Powerstore REST API Timeout
	PowerStoreAPITimeout = "<X_CSI_POWERSTORE_API_TIMEOUT>"

	// PodmonArrayConnectivityTimeout - Podmon Array Connectivity Timeout
	PodmonArrayConnectivityTimeout = "<X_CSI_PODMON_ARRAY_CONNECTIVITY_TIMEOUT>"

	// Deprecated: PowerStoreNfsClientPort - NFS Client Port
	PowerStoreNfsClientPort = "<X_CSI_NFS_CLIENT_PORT>"

	// Deprecated: PowerStoreNfsClientPort - NFS Server Port
	PowerStoreNfsServerPort = "<X_CSI_NFS_SERVER_PORT>"

	// Deprecated: PowerStoreNfsExportDirectory - NFS Export Directory
	PowerStoreNfsExportDirectory = "<X_CSI_NFS_EXPORT_DIRECTORY>"

	// CSMDREnabled - Flag to indicate if CSM-DR is enabled
	CSMDREnabled string = "<X_CSM_DR_ENABLED>"

	// PowerStoreMetricsPollInterval - Poll interval for metrics collection
	PowerStoreMetricsPollInterval string = "<X_CSI_METRICS_POLL_INTERVAL>"

	// CSMDRBindPort - Bind port for CSM-DR controller initialization
	CSMDRBindPort string = "<X_CSM_DR_BIND_PORT>"

	// CsiPowerstoreCSIAddonsReplEnabled - CSI Addons Replication Enabled flag
	CsiPowerstoreCSIAddonsReplEnabled = "<X_CSI_CSIADDONS_REPLICATION_ENABLED>"

	// CsiMonitorEnabled - Monitor service enabled flag
	CsiMonitorEnabled string = "<X_CSI_ALERT_MONITOR_ENABLED>"

	// CsiMonitorPollInterval - Monitor service poll interval
	CsiMonitorPollInterval string = "<X_CSI_ALERT_MONITOR_POLL_INTERVAL>"
)

// PrecheckPowerStore do input validation
func PrecheckPowerStore(ctx context.Context, cr *csmv1.ContainerStorageModule, operatorConfig operatorutils.OperatorConfig, ct client.Client) error {
	log := logger.GetLogger(ctx)
	// Check for secret only
	config := cr.Name + "-config"

	if cr.Spec.Driver.AuthSecret != "" {
		config = cr.Spec.Driver.AuthSecret
	}

	version, err := operatorutils.GetVersion(ctx, cr, operatorConfig)
	if err != nil {
		return err
	}
	// Check if driver version is supported by doing a stat on a config file
	configFilePath := fmt.Sprintf("%s/driverconfig/powerstore/%s/driver-config-params.yaml", operatorConfig.ConfigDirectory, version)
	if _, err := os.Stat(configFilePath); os.IsNotExist(err) {
		log.Errorw("PreCheckPowerStore failed in version check", "Error", err.Error())
		return fmt.Errorf("%s %s not supported", csmv1.PowerStore, version)
	}

	// Default values
	skipCertValid := true
	certCount := 1

	// Check environment variables from the CR spec
	if cr.Spec.Driver.Common != nil {
		for _, env := range cr.Spec.Driver.Common.Envs {
			switch env.Name {
			case "X_CSI_POWERSTORE_SKIP_CERTIFICATE_VALIDATION":
				certTempCheck, err := strconv.ParseBool(env.Value)
				if err != nil {
					return fmt.Errorf("invalid value for X_CSI_POWERSTORE_SKIP_CERTIFICATE_VALIDATION: %s (%v)", env.Value, err)
				}
				skipCertValid = certTempCheck

			case "CERT_SECRET_COUNT":
				certTempCount, err := strconv.ParseInt(env.Value, 0, 8)
				if err != nil {
					return fmt.Errorf("invalid value for CERT_SECRET_COUNT: %s (%v)", env.Value, err)
				}
				certCount = int(certTempCount)
			}
		}
	}

	secrets := []string{config}
	log.Debugw("preCheck", "secrets", len(secrets), "certCount", certCount, "Namespace", cr.Namespace)
	if !skipCertValid {
		for i := 0; i < certCount; i++ {
			secrets = append(secrets, fmt.Sprintf("%s-certs-%d", cr.Name, i))
		}
	}

	for _, name := range secrets {
		found := &corev1.Secret{}
		err := ct.Get(ctx, types.NamespacedName{Name: name, Namespace: cr.GetNamespace()}, found)
		if err != nil {
			log.Error(err, " Failed query for secret ", name, "Namespace", cr.Namespace)
			if errors.IsNotFound(err) {
				return fmt.Errorf("failed to find secret %s", name)
			}
		}
	}

	// Check for metrics TLS secret if metrics is enabled with TLS
	if isDriverMetricsTLSEnabled(*cr) {
		found := &corev1.Secret{}
		secretName := cr.Spec.Driver.Metrics.TLSCertSecret
		err := ct.Get(ctx, types.NamespacedName{Name: secretName, Namespace: cr.GetNamespace()}, found)
		if err != nil {
			log.Error(err, "Failed query for metrics TLS secret", secretName, "Namespace", cr.Namespace)
			if errors.IsNotFound(err) {
				return fmt.Errorf("failed to find metrics TLS secret %s", secretName)
			}
			return err
		}
	}

	return nil
}

// ModifyPowerstoreCR -
func ModifyPowerstoreCR(yamlString string, cr csmv1.ContainerStorageModule, fileType string) string {
	// Parameters to initialise CR values
	nodePrefix := ""
	fcPortFilter := ""
	nfsAcls := ""
	healthMonitorController := ""
	chap := ""
	healthMonitorNode := ""
	powerstoreExternalAccess := ""
	powerstoreExclusiveAccess := "false"
	nfsAutoSelect := "false"
	zoneTopologyKey := "topology.kubernetes.io/zone"
	storageCapacity := "false"
	maxVolumesPerNode := ""
	volumeDisconnectMaxRetries := "5"
	volumeDisconnectRetryInterval := "5s"
	volumeDisconnectTimeoutSeconds := "120s"
	powerstoreAPITimeout := "120s"
	podmonArrayConnectivityTimeout := "10s"
	debug := "false"
	authEnabled := ""
	foundAuthEnv := false
	enableCSMDR := GetDriverCommonEnv(cr, "X_CSM_DR_ENABLED", "true")
	drBindPort := GetDriverCommonEnv(cr, "X_CSM_DR_BIND_PORT", "8082")
	csiAddonsReplEnabled := GetDriverCommonEnv(cr, "X_CSI_CSIADDONS_REPLICATION_ENABLED", "false")
	monitorEnabled := GetDriverCommonEnv(cr, "X_CSI_ALERT_MONITOR_ENABLED", "true")
	monitorPollInterval := GetDriverCommonEnv(cr, "X_CSI_ALERT_MONITOR_POLL_INTERVAL", "5m")
	// DEP-A: capacity poll interval for zone-pool background refresh (FR-3).
	// Default 5m; operators can override via spec.driver.controller.envs.
	capacityPollInterval := "5m"

	authorizationModuleFound := false

	nfsClientPort := "unused"
	nfsServerPort := "unused"
	nfsExportDirectory := "/var/lib/dell/nfs"

	fsckEnabled := GetDriverCommonEnv(cr, CsiFsCheckEnabled, "false")
	fsckMode := GetDriverCommonEnv(cr, CsiFsCheckMode, "checkOnly")
	spaceReclamationEnabled := GetDriverCommonEnv(cr, CsiSpaceReclamationEnabled, "false")
	spaceReclamationSchedule := GetDriverCommonEnv(cr, CsiSpaceReclamationSchedule, "")
	spaceReclamationMaxConcurrent := GetDriverCommonEnv(cr, CsiSpaceReclamationMaxConcurrent, "")
	spaceReclamationTimeOut := GetDriverCommonEnv(cr, CsiSpaceReclamationTimeOut, "")

	// Metrics configuration
	metricsEnabled := "false"
	metricsPort := "8443"
	metricsTLSCertFile := ""
	metricsTLSKeyFile := ""
	metricsLeaderElectionEnabled := "false"
	metricsLeaderElectionLeaseDuration := "60s"
	metricsLeaderElectionRenewDeadline := "40s"
	metricsLeaderElectionRetryPeriod := "5s"
	metricsPollInterval := "30s"
	metricsCollectionCacheTTL := "25s"
	metricsArrayRateLimit := "100"
	metricsArrayTimeout := "30s"
	metricsArrayCBThreshold := "3"
	metricsArrayCBResetTimeout := "30s"

	if cr.Spec.Driver.Metrics != nil {
		if cr.Spec.Driver.Metrics.Enabled {
			metricsEnabled = "true"
		}
		if cr.Spec.Driver.Metrics.Port != 0 {
			metricsPort = fmt.Sprintf("%d", cr.Spec.Driver.Metrics.Port)
		}
		if isDriverMetricsTLSEnabled(cr) {
			metricsTLSCertFile = "/etc/metrics-tls/tls.crt"
			metricsTLSKeyFile = "/etc/metrics-tls/tls.key"
		}
		if cr.Spec.Driver.Metrics.LeaderElection != nil {
			if cr.Spec.Driver.Metrics.LeaderElection.Enabled != nil {
				if *cr.Spec.Driver.Metrics.LeaderElection.Enabled {
					metricsLeaderElectionEnabled = "true"
				}
			}
			if cr.Spec.Driver.Metrics.LeaderElection.LeaseDuration != "" {
				metricsLeaderElectionLeaseDuration = cr.Spec.Driver.Metrics.LeaderElection.LeaseDuration
			}
			if cr.Spec.Driver.Metrics.LeaderElection.RenewDeadline != "" {
				metricsLeaderElectionRenewDeadline = cr.Spec.Driver.Metrics.LeaderElection.RenewDeadline
			}
			if cr.Spec.Driver.Metrics.LeaderElection.RetryPeriod != "" {
				metricsLeaderElectionRetryPeriod = cr.Spec.Driver.Metrics.LeaderElection.RetryPeriod
			}
		}
		if cr.Spec.Driver.Metrics.Collection != nil {
			if cr.Spec.Driver.Metrics.Collection.Interval != "" {
				metricsPollInterval = cr.Spec.Driver.Metrics.Collection.Interval
			}
			if cr.Spec.Driver.Metrics.Collection.CacheTTL != "" {
				metricsCollectionCacheTTL = cr.Spec.Driver.Metrics.Collection.CacheTTL
			}
		}
		if cr.Spec.Driver.Metrics.Array != nil {
			if cr.Spec.Driver.Metrics.Array.RateLimit != 0 {
				metricsArrayRateLimit = strconv.Itoa(int(cr.Spec.Driver.Metrics.Array.RateLimit))
			}
			if cr.Spec.Driver.Metrics.Array.Timeout != "" {
				metricsArrayTimeout = cr.Spec.Driver.Metrics.Array.Timeout
			}
			if cr.Spec.Driver.Metrics.Array.CircuitBreaker != nil {
				metricsArrayCBThreshold = metricsPositiveIntOrDefault(cr.Spec.Driver.Metrics.Array.CircuitBreaker.Threshold, 3)
				metricsArrayCBResetTimeout = metricsDurationOrDefault(cr.Spec.Driver.Metrics.Array.CircuitBreaker.ResetTimeout, "30s")
			}
		}
	}

	for _, mod := range cr.Spec.Modules {
		if mod.Name == csmv1.Authorization {
			authorizationModuleFound = true
			break
		}
	}

	if cr.Spec.Driver.Common != nil {
		for _, env := range cr.Spec.Driver.Common.Envs {
			if env.Name == "GOPOWERSTORE_DEBUG" {
				debug = env.Value
			}
			if env.Name == "X_CSI_POWERSTORE_API_TIMEOUT" && env.Value != "" {
				powerstoreAPITimeout = env.Value
			}
			if env.Name == "X_CSI_PODMON_ARRAY_CONNECTIVITY_TIMEOUT" && env.Value != "" {
				podmonArrayConnectivityTimeout = env.Value
			}
		}
	}

	switch fileType {
	case "Node":
		if cr.Spec.Driver.Common != nil {
			for _, env := range cr.Spec.Driver.Common.Envs {
				if env.Name == "X_CSI_POWERSTORE_NODE_NAME_PREFIX" {
					nodePrefix = env.Value
				}
				if env.Name == "X_CSI_FC_PORTS_FILTER_FILE_PATH" {
					fcPortFilter = env.Value
				}
			}
		}
		if cr.Spec.Driver.Node != nil {
			for _, env := range cr.Spec.Driver.Node.Envs {
				if env.Name == "X_CSI_POWERSTORE_ENABLE_CHAP" {
					chap = env.Value
				}
				if env.Name == "X_CSI_HEALTH_MONITOR_ENABLED" {
					healthMonitorNode = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_MAX_VOLUMES_PER_NODE" {
					maxVolumesPerNode = env.Value
				}
				if env.Name == "X_CSI_VOLUME_DISCONNECT_MAX_RETRIES" {
					volumeDisconnectMaxRetries = env.Value
				}
				if env.Name == "X_CSI_VOLUME_DISCONNECT_RETRY_INTERVAL" {
					volumeDisconnectRetryInterval = env.Value
				}
				if env.Name == "X_CSI_VOLUME_DISCONNECT_TIMEOUT_SECONDS" {
					volumeDisconnectTimeoutSeconds = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_NFS_AUTO_SELECT" {
					nfsAutoSelect = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY" {
					zoneTopologyKey = env.Value
				}
				// DEP-A: capacity poll interval for zone-pool background refresh
				if env.Name == "X_CSI_CAPACITY_POLL_INTERVAL" {
					capacityPollInterval = env.Value
				}
			}
		}

		// Set the env. whether authorization is enabled or not in the node to trim the tenant prefix in the driver

		if authorizationModuleFound {
			if cr.Spec.Driver.Node == nil {
				cr.Spec.Driver.Node = &csmv1.ContainerTemplate{}
			}
			if cr.Spec.Driver.Node.Envs == nil {
				cr.Spec.Driver.Node.Envs = []corev1.EnvVar{}
			}

			if cr.Spec.Driver.Node != nil {
				// Check if env already exists
				for i, env := range cr.Spec.Driver.Node.Envs {
					if env.Name == "X_CSM_AUTH_ENABLED" {
						for _, mod := range cr.Spec.Modules {
							if mod.Name == csmv1.Authorization {
								expectedValue := strconv.FormatBool(mod.Enabled)
								if env.Value != expectedValue {
									// Update the existing env var
									cr.Spec.Driver.Node.Envs[i].Value = expectedValue
								}
								authEnabled = expectedValue
								foundAuthEnv = true
								break
							}
						}
						break
					}
				}
				if !foundAuthEnv {
					for _, mod := range cr.Spec.Modules {
						if mod.Name == csmv1.Authorization {
							authEnabled = strconv.FormatBool(mod.Enabled)
							cr.Spec.Driver.Node.Envs = append(cr.Spec.Driver.Node.Envs, corev1.EnvVar{
								Name:  "X_CSM_AUTH_ENABLED",
								Value: authEnabled,
							})
							break
						}
					}
				}
			}
		}

		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreNodeNamePrefix, nodePrefix)
		yamlString = strings.ReplaceAll(yamlString, CsiFcPortFilterFilePath, fcPortFilter)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreEnableChap, chap)
		yamlString = strings.ReplaceAll(yamlString, CsiHealthMonitorEnabled, healthMonitorNode)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreNfsAutoSelect, nfsAutoSelect)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreZoneTopologyKey, zoneTopologyKey)
		yamlString = strings.ReplaceAll(yamlString, CsiCapacityPollInterval, capacityPollInterval)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreMaxVolumesPerNode, maxVolumesPerNode)
		yamlString = strings.ReplaceAll(yamlString, VolumeDisconnectMaxRetries, volumeDisconnectMaxRetries)
		yamlString = strings.ReplaceAll(yamlString, VolumeDisconnectRetryInterval, volumeDisconnectRetryInterval)
		yamlString = strings.ReplaceAll(yamlString, VolumeDisconnectTimeoutSeconds, volumeDisconnectTimeoutSeconds)
		yamlString = strings.ReplaceAll(yamlString, CSMNameSpace, cr.Namespace)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreDebug, debug)
		yamlString = strings.ReplaceAll(yamlString, CSMAuthEnabled, authEnabled)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreAPITimeout, powerstoreAPITimeout)
		yamlString = strings.ReplaceAll(yamlString, PodmonArrayConnectivityTimeout, podmonArrayConnectivityTimeout)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreNfsClientPort, nfsClientPort)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreNfsServerPort, nfsServerPort)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreNfsExportDirectory, nfsExportDirectory)
		yamlString = strings.ReplaceAll(yamlString, CSMDREnabled, enableCSMDR)
		yamlString = strings.ReplaceAll(yamlString, CSMDRBindPort, drBindPort)

		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsEnabled, metricsEnabled)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsPort, metricsPort)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSCertFile, metricsTLSCertFile)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSKeyFile, metricsTLSKeyFile)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionEnabled, metricsLeaderElectionEnabled)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionLeaseDuration, metricsLeaderElectionLeaseDuration)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionRenewDeadline, metricsLeaderElectionRenewDeadline)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionRetryPeriod, metricsLeaderElectionRetryPeriod)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreMetricsPollInterval, metricsPollInterval)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsCollectionCacheTTL, metricsCollectionCacheTTL)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayRateLimit, metricsArrayRateLimit)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayTimeout, metricsArrayTimeout)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayCBThreshold, metricsArrayCBThreshold)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayCBResetTimeout, metricsArrayCBResetTimeout)

		yamlString = SubstituteEnvVar(yamlString, CsiFsCheckEnabled, fsckEnabled)
		yamlString = SubstituteEnvVar(yamlString, CsiFsCheckMode, fsckMode)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationEnabled, spaceReclamationEnabled)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationSchedule, spaceReclamationSchedule)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationMaxConcurrent, spaceReclamationMaxConcurrent)
		yamlString = SubstituteEnvVar(yamlString, CsiSpaceReclamationTimeOut, spaceReclamationTimeOut)

	case "Controller":
		if cr.Spec.Driver.Controller != nil {
			for _, env := range cr.Spec.Driver.Controller.Envs {
				if env.Name == "X_CSI_NFS_ACLS" {
					nfsAcls = env.Value
				}
				if env.Name == "X_CSI_HEALTH_MONITOR_ENABLED" {
					healthMonitorController = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_EXTERNAL_ACCESS" {
					powerstoreExternalAccess = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_EXCLUSIVE_ACCESS" {
					powerstoreExclusiveAccess = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_NFS_AUTO_SELECT" {
					nfsAutoSelect = env.Value
				}
				if env.Name == "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY" {
					zoneTopologyKey = env.Value
				}
				// DEP-A: capacity poll interval for zone-pool background refresh
				if env.Name == "X_CSI_CAPACITY_POLL_INTERVAL" {
					capacityPollInterval = env.Value
				}
				if env.Name == "X_CSI_CSIADDONS_REPLICATION_ENABLED" {
					csiAddonsReplEnabled = env.Value
				}
			}
		}
		yamlString = strings.ReplaceAll(yamlString, CsiNfsAcls, nfsAcls)
		yamlString = strings.ReplaceAll(yamlString, CsiHealthMonitorEnabled, healthMonitorController)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreExternalAccess, powerstoreExternalAccess)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreExclusiveAccess, powerstoreExclusiveAccess)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreNfsAutoSelect, nfsAutoSelect)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreZoneTopologyKey, zoneTopologyKey)
		yamlString = strings.ReplaceAll(yamlString, CsiCapacityPollInterval, capacityPollInterval)
		yamlString = strings.ReplaceAll(yamlString, CSMNameSpace, cr.Namespace)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreDebug, debug)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreAPITimeout, powerstoreAPITimeout)
		yamlString = strings.ReplaceAll(yamlString, PodmonArrayConnectivityTimeout, podmonArrayConnectivityTimeout)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreNfsClientPort, nfsClientPort)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreNfsServerPort, nfsServerPort)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreNfsExportDirectory, nfsExportDirectory)
		yamlString = strings.ReplaceAll(yamlString, CSMDREnabled, enableCSMDR)
		yamlString = strings.ReplaceAll(yamlString, CSMDRBindPort, drBindPort)
		yamlString = strings.ReplaceAll(yamlString, CsiPowerstoreCSIAddonsReplEnabled, csiAddonsReplEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiMonitorEnabled, monitorEnabled)
		yamlString = strings.ReplaceAll(yamlString, CsiMonitorPollInterval, monitorPollInterval)

		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsEnabled, metricsEnabled)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsPort, metricsPort)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSCertFile, metricsTLSCertFile)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsTLSKeyFile, metricsTLSKeyFile)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionEnabled, metricsLeaderElectionEnabled)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionLeaseDuration, metricsLeaderElectionLeaseDuration)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionRenewDeadline, metricsLeaderElectionRenewDeadline)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsLeaderElectionRetryPeriod, metricsLeaderElectionRetryPeriod)
		yamlString = strings.ReplaceAll(yamlString, PowerStoreMetricsPollInterval, metricsPollInterval)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsCollectionCacheTTL, metricsCollectionCacheTTL)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayRateLimit, metricsArrayRateLimit)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayTimeout, metricsArrayTimeout)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayCBThreshold, metricsArrayCBThreshold)
		yamlString = strings.ReplaceAll(yamlString, constants.CsiMetricsArrayCBResetTimeout, metricsArrayCBResetTimeout)
	case "CSIDriverSpec":
		if cr.Spec.Driver.CSIDriverSpec != nil && cr.Spec.Driver.CSIDriverSpec.StorageCapacity != nil && *cr.Spec.Driver.CSIDriverSpec.StorageCapacity {
			storageCapacity = "true"
		}
		yamlString = strings.ReplaceAll(yamlString, CsiStorageCapacityEnabled, storageCapacity)
	}
	return yamlString
}

func getApplyCertVolumePowerstore(cr csmv1.ContainerStorageModule) (*acorev1.VolumeApplyConfiguration, error) {
	skipCertValid := true
	certCount := 1

	if cr.Spec.Driver.Common != nil {
		if len(cr.Spec.Driver.Common.Envs) == 0 ||
			(len(cr.Spec.Driver.Common.Envs) == 1 && cr.Spec.Driver.Common.Envs[0].Name != "CERT_SECRET_COUNT") {
			certCount = 0
		}
		for _, env := range cr.Spec.Driver.Common.Envs {
			if env.Name == "X_CSI_POWERSTORE_SKIP_CERTIFICATE_VALIDATION" {
				b, err := strconv.ParseBool(env.Value)
				if err != nil {
					return nil, fmt.Errorf("%s is an invalid value for X_CSI_POWERSTORE_SKIP_CERTIFICATE_VALIDATION: %v", env.Value, err)
				}
				skipCertValid = b
			}
			if env.Name == "CERT_SECRET_COUNT" {
				d, err := strconv.ParseInt(env.Value, 0, 8)
				if err != nil {
					return nil, fmt.Errorf("%s is an invalid value for CERT_SECRET_COUNT: %v", env.Value, err)
				}
				certCount = int(d)
			}
		}
	} else {
		skipCertValid = true
		certCount = 0
	}

	name := "certs"
	volume := acorev1.VolumeApplyConfiguration{
		Name: &name,
		VolumeSourceApplyConfiguration: acorev1.VolumeSourceApplyConfiguration{
			Projected: &acorev1.ProjectedVolumeSourceApplyConfiguration{
				Sources: []acorev1.VolumeProjectionApplyConfiguration{},
			},
		},
	}

	if !skipCertValid {
		for i := 0; i < certCount; i++ {
			localname := fmt.Sprintf("%s-certs-%d", cr.Name, i)
			value := fmt.Sprintf("cert-%d", i)
			source := acorev1.SecretProjectionApplyConfiguration{
				LocalObjectReferenceApplyConfiguration: acorev1.LocalObjectReferenceApplyConfiguration{Name: &localname},
				Items: []acorev1.KeyToPathApplyConfiguration{
					{
						Key:  &value,
						Path: &value,
					},
				},
			}
			volume.VolumeSourceApplyConfiguration.Projected.Sources = append(volume.VolumeSourceApplyConfiguration.Projected.Sources, acorev1.VolumeProjectionApplyConfiguration{Secret: &source})

		}
	}

	return &volume, nil
}
