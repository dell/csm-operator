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

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	osruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.

	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	crzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	filters "sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/yaml"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/controllers"
	"github.com/dell/csm-operator/core"
	k8sClient "github.com/dell/csm-operator/k8s"
	"github.com/dell/csm-operator/pkg/logger"
	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	//+kubebuilder:scaffold:imports
)

const (
	// ConfigDir path to driver deployment files
	ConfigDir = "/etc/config/dell-csm-operator"
	// Operatorconfig subfolder for deployment files
	Operatorconfig = "operatorconfig"
	// K8sMinimumSupportedVersion is the minimum supported version for k8s
	K8sMinimumSupportedVersion = "1.35"
	// K8sMaximumSupportedVersion is the maximum supported version for k8s
	K8sMaximumSupportedVersion = "1.37"
	// SidecarImagesPath is the relative path to the sidecar image matrix under the config directory.
	SidecarImagesPath = "driverconfig/common/sidecar-images.yaml"
)

var (
	scheme         = runtime.NewScheme()
	setupLog       = ctrl.Log.WithName("setup")
	ManifestSemver = "dev"
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(csmv1.AddToScheme(scheme))

	utilruntime.Must(apiextv1.AddToScheme(scheme))

	utilruntime.Must(certmanagerv1.AddToScheme(scheme))

	utilruntime.Must(gatewayv1.Install(scheme))

	//+kubebuilder:scaffold:scheme
}

func printVersion(log *zap.SugaredLogger) {
	log.Debugf("Operator Version: %s, Build Time: %s", ManifestSemver, core.CommitTime.Format(time.RFC1123))
	log.Debugf("Go Version: %s", osruntime.Version())
	log.Debugf("Go OS/Arch: %s/%s", osruntime.GOOS, osruntime.GOARCH)
}

var (
	isOpenShift = func(log *zap.SugaredLogger) (bool, error) {
		return k8sClient.IsOpenShift(log)
	}

	getKubeAPIServerVersion = func() (*version.Info, error) {
		return k8sClient.GetKubeAPIServerVersion()
	}

	getConfigDir = func() string {
		return ConfigDir
	}

	// getk8sPathFn resolves the sidecar-images.yaml "overrides" key to apply
	// for the running k8s version (empty string means "use the default image
	// set with no override"). Named getk8sPathFn/getk8sPath for historical
	// reasons (it used to return a whole file path back when sidecar images
	// were split across one file per k8s version).
	getk8sPathFn = func(log *zap.SugaredLogger, kubeVersion string, currentVersion, minVersion, maxVersion float64) string {
		return getk8sPath(log, kubeVersion, currentVersion, minVersion, maxVersion)
	}

	getK8sMinimumSupportedVersion = func() string {
		return K8sMinimumSupportedVersion
	}

	getK8sMaximumSupportedVersion = func() string {
		return K8sMaximumSupportedVersion
	}

	yamlUnmarshal = func(data []byte, v interface{}, opts ...yaml.JSONOpt) error {
		return yaml.Unmarshal(data, v, opts...)
	}
)

// getClusterID retrieves the unique cluster identifier from the kube-system namespace UID.
// This provides a consistent cluster_id label for multi-cluster metric aggregation.
var getClusterID = func(client kubernetes.Interface) string {
	ns, err := client.CoreV1().Namespaces().Get(context.Background(), "kube-system", metav1.GetOptions{})
	if err != nil {
		setupLog.Error(err, "Failed to get kube-system namespace for cluster ID")
		return "unknown"
	}
	return string(ns.UID)
}

func getOperatorConfig(log *zap.SugaredLogger) (operatorutils.OperatorConfig, error) {
	cfg := operatorutils.OperatorConfig{}

	isOpenShift, err := isOpenShift(log)
	if err != nil {
		log.Info(fmt.Sprintf("isOpenShift returned %v err %v", isOpenShift, err))
	}
	cfg.IsOpenShift = isOpenShift
	if isOpenShift {
		log.Infof("Openshift environment")
	} else {
		log.Infof("Kubernetes environment")
	}
	kubeAPIServerVersion, err := getKubeAPIServerVersion()
	if err != nil {
		log.Errorf("failed to get Kubernetes API server version: %v", err)
		return cfg, fmt.Errorf("unable to determine Kubernetes API server version: %w", err)
	}
	// Defensive nil check (should not happen if err == nil, but be safe)
	if kubeAPIServerVersion == nil {
		return cfg, errors.New("kubernetes API server version is unexpectedly nil")
	}

	// format the required k8s version
	majorVersion := kubeAPIServerVersion.Major
	minorVersion := strings.TrimSuffix(kubeAPIServerVersion.Minor, "+")
	kubeVersion := fmt.Sprintf("%s.%s", majorVersion, minorVersion)

	minVersion := 0.0
	maxVersion := 0.0

	minVersion, err = strconv.ParseFloat(getK8sMinimumSupportedVersion(), 64)
	if err != nil {
		log.Info(fmt.Sprintf("minVersion %s", getK8sMinimumSupportedVersion()))
	}
	maxVersion, err = strconv.ParseFloat(getK8sMaximumSupportedVersion(), 64)
	if err != nil {
		log.Info(fmt.Sprintf("maxVersion %s", getK8sMaximumSupportedVersion()))
	}

	currentVersion, err := strconv.ParseFloat(kubeVersion, 64)
	if err != nil {
		log.Infof("currentVersion is %s", kubeVersion)
	}

	overrideKey := getk8sPathFn(log, kubeVersion, currentVersion, minVersion, maxVersion)

	_, err = os.ReadDir(filepath.Clean(getConfigDir()))
	if err != nil {
		log.Errorw(err.Error(), "cannot find driver config path", getConfigDir())
		cfg.ConfigDirectory = Operatorconfig
		log.Infof("Use ConfigDirectory %s", cfg.ConfigDirectory)
	} else {
		cfg.ConfigDirectory = filepath.Clean(getConfigDir())
		log.Infof("Use ConfigDirectory %s", cfg.ConfigDirectory)
	}

	sidecarPath := filepath.Join(cfg.ConfigDirectory, SidecarImagesPath)
	buf, err := os.ReadFile(sidecarPath)
	if err != nil {
		return cfg, fmt.Errorf("reading sidecar images file %s: %w", sidecarPath, err)
	}

	var sidecarImages operatorutils.SidecarImagesConfig
	err = yamlUnmarshal(buf, &sidecarImages)
	if err != nil {
		return cfg, fmt.Errorf("unmarshalling: %v", err)
	}

	cfg.K8sVersion = sidecarImages.ResolveK8sImages(overrideKey)

	return cfg, nil
}

// getk8sPath returns the sidecar-images.yaml "overrides" key to merge on top
// of the default image set for the running k8s version:
//   - "" (no override, default images only) when the running version is
//     older than K8sMinimumSupportedVersion
//   - K8sMaximumSupportedVersion when the running version is newer than the
//     newest supported version
//   - the running version itself otherwise
func getk8sPath(log *zap.SugaredLogger, kubeVersion string, currentVersion, minVersion, maxVersion float64) string {
	if currentVersion < minVersion {
		log.Infof("Installed k8s version %s is less than the minimum supported k8s version %s , hence using the default configurations", kubeVersion, K8sMinimumSupportedVersion)
		return ""
	}
	if currentVersion > maxVersion {
		log.Infof("Installed k8s version %s is greater than the maximum supported k8s version %s , hence using the latest available configurations", kubeVersion, K8sMaximumSupportedVersion)
		return K8sMaximumSupportedVersion
	}
	log.Infof("Current kubernetes version is %s which is a supported version ", kubeVersion)
	return kubeVersion
}

var (
	getConfigOrDie = func() *rest.Config {
		return ctrl.GetConfigOrDie()
	}

	newManager = func(config *rest.Config, options manager.Options) (manager.Manager, error) {
		return ctrl.NewManager(config, options)
	}

	newConfigOrDie = func(c *rest.Config) *kubernetes.Clientset {
		return kubernetes.NewForConfigOrDie(c)
	}

	getSetupWithManagerFn = func(r *controllers.ContainerStorageModuleReconciler) func(mgr ctrl.Manager, limiter workqueue.TypedRateLimiter[reconcile.Request], maxReconcilers int) error {
		return r.SetupWithManager
	}

	osExit = func(code int) {
		os.Exit(code)
	}

	initFlags = func() crzap.Options {
		flags.metricsBindAddress = flag.String("metrics-bind-address", ":8443", "The address the metric endpoint binds to.")
		flags.healthProbeBindAddress = flag.String("health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
		flags.leaderElect = flag.Bool("leader-elect", false,
			"Enable leader election for controller manager. "+
				"Enabling this will ensure there is only one active controller manager.")
		flags.secureMetrics = flag.Bool("metrics-secure", true,
			"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
		opts := initZapFlags()
		flag.Parse()
		return opts
	}

	initZapFlags = func() crzap.Options {
		opts := crzap.Options{
			Development: true,
		}
		opts.BindFlags(flag.CommandLine)
		return opts
	}

	getControllerWatchCh = func() chan (struct{}) {
		return controllers.StopWatch
	}

	setupSignalHandler = func() context.Context {
		return ctrl.SetupSignalHandler()
	}
)

var flags struct {
	metricsBindAddress     *string
	healthProbeBindAddress *string
	leaderElect            *bool
	secureMetrics          *bool
	zapOpts                crzap.Options
}

// checkAuthzBoundaryPolicyAtStartup logs the state of the authorization-boundary
// ValidatingAdmissionPolicy once at startup, so the cluster is never silently unprotected:
// a Warn when the policy is not installed, and a Warn when its operator-ServiceAccount
// exclusion does not name operatorNamespace (a policy rendered for another namespace).
// Best-effort and advisory; never fatal. The reconciler additionally raises a Warning
// Event on each CR when the policy is missing (see csm_controller.go). On OpenShift it also
// warns when the OpenShift overlay policy (privileged-SCC check) is missing.
func checkAuthzBoundaryPolicyAtStartup(ctx context.Context, log *zap.SugaredLogger, k8sClient kubernetes.Interface, operatorNamespace string, isOpenShift bool) {
	state, exclusionMatches, err := operatorutils.CheckAuthzBoundaryPolicyExclusion(ctx, k8sClient, operatorNamespace)
	switch state {
	case operatorutils.AuthzBoundaryPolicyPresent:
		if !exclusionMatches {
			log.Warnw("authorization-boundary ValidatingAdmissionPolicy does not exclude a ServiceAccount in the operator namespace; "+
				"the operator's own ContainerStorageModule spec updates will be evaluated against the policy. "+
				"Re-render the policy with 'make static-policy OPERATOR_NAMESPACE=<namespace> OPERATOR_SA_NAME=<serviceaccount>' "+
				"(see config/authorization-boundary-policy/README.md)",
				"policy", operatorutils.AuthzBoundaryPolicyName,
				"condition", operatorutils.AuthzBoundaryExclusionConditionName,
				"operatorNamespace", operatorNamespace)
			return
		}
		if isOpenShift {
			switch ocpState, _ := operatorutils.CheckAuthzBoundaryOCPPolicy(ctx, k8sClient); ocpState {
			case operatorutils.AuthzBoundaryPolicyMissing:
				log.Warnw(operatorutils.AuthzBoundaryOCPPolicyMissingMessage, "policy", operatorutils.AuthzBoundaryOCPPolicyName)
				return
			case operatorutils.AuthzBoundaryPolicyNotEnforced:
				log.Warnw(operatorutils.AuthzBoundaryOCPPolicyNotEnforcedMessage, "policy", operatorutils.AuthzBoundaryOCPPolicyName)
				return
			}
		}
		log.Infow("authorization-boundary ValidatingAdmissionPolicy is present", "policy", operatorutils.AuthzBoundaryPolicyName)
	case operatorutils.AuthzBoundaryPolicyMissing:
		log.Warnw(operatorutils.AuthzBoundaryPolicyMissingMessage, "policy", operatorutils.AuthzBoundaryPolicyName)
	case operatorutils.AuthzBoundaryPolicyNotEnforced:
		log.Warnw(operatorutils.AuthzBoundaryPolicyNotEnforcedMessage, "policy", operatorutils.AuthzBoundaryPolicyName)
	default:
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		log.Infow("could not verify authorization-boundary ValidatingAdmissionPolicy presence", "policy", operatorutils.AuthzBoundaryPolicyName, "error", errMsg)
	}
}

func main() {
	opts := initFlags()

	_, log := logger.GetNewContextWithLogger("main")

	ctrl.SetLogger(crzap.New(crzap.UseFlagOptions(&opts)))

	printVersion(log)
	operatorConfig, err := getOperatorConfig(log)
	if err != nil {
		setupLog.Error(err, "unable to get operator config")
		osExit(1)
		return
	}
	restConfig := getConfigOrDie()

	var tlsOpts []func(*tls.Config)
	disableHTTP2 := func(c *tls.Config) {
		c.NextProtos = []string{"http/1.1"}
	}
	tlsOpts = append(tlsOpts, disableHTTP2)

	mgr, err := newManager(restConfig, ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress:    *flags.metricsBindAddress,
			SecureServing:  *flags.secureMetrics,
			TLSOpts:        tlsOpts,
			FilterProvider: filters.WithAuthenticationAndAuthorization,
		},
		HealthProbeBindAddress: *flags.healthProbeBindAddress,
		LeaderElection:         *flags.leaderElect,
		LeaderElectionID:       "090cae6a.dell.com",
		WebhookServer: webhook.NewServer(webhook.Options{ // Corrected webhook initialization
			Port: 9443,
		}),
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		osExit(1)
		return
	}

	eventBroadcaster := record.NewBroadcaster()
	eventBroadcaster.StartLogging(log.Infof)
	k8sClient := newConfigOrDie(restConfig)
	eventBroadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: k8sClient.CoreV1().Events("")})
	recorder := eventBroadcaster.NewRecorder(clientgoscheme.Scheme, corev1.EventSource{Component: "csm"})

	expRateLimiter := workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](5*time.Millisecond, 120*time.Second)
	operatorMetrics := controllers.NewOperatorMetrics(ctrlmetrics.Registry)

	// Get cluster ID from kube-system namespace UID for multi-cluster metric identification
	clusterID := getClusterID(k8sClient)
	setupLog.Info("Cluster ID determined", "cluster_id", clusterID)

	r := &controllers.ContainerStorageModuleReconciler{
		Client:               mgr.GetClient(),
		K8sClient:            k8sClient,
		Log:                  log,
		Scheme:               mgr.GetScheme(),
		EventRecorder:        recorder,
		Config:               operatorConfig,
		ContentWatchChannels: make(map[string]chan struct{}),
		ContentWatchLock:     sync.Mutex{},
		Metrics:              operatorMetrics,
		ClusterID:            clusterID,
	}

	setupWithManager := getSetupWithManagerFn(r)
	if err := setupWithManager(mgr, expRateLimiter, 1); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ContainerStorageModule")
		osExit(1)
		return
	}
	defer close(getControllerWatchCh())
	//+kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		osExit(1)
		return
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		osExit(1)
		return
	}

	checkAuthzBoundaryPolicyAtStartup(context.Background(), log, k8sClient, operatorutils.GetOperatorNamespace(), operatorConfig.IsOpenShift)

	setupLog.Info("starting manager")
	if err := mgr.Start(setupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		osExit(1)
	}
}
