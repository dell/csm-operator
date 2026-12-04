//  Copyright © 2025-2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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
	"errors"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/dell/csm-operator/controllers"
	"github.com/dell/csm-operator/k8s"
	"github.com/dell/csm-operator/pkg/logger"
	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	crzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	crrecorder "sigs.k8s.io/controller-runtime/pkg/recorder"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/conversion"
	"sigs.k8s.io/yaml"
)

func TestPrintVersion(_ *testing.T) {
	_, log := logger.GetNewContextWithLogger("main")
	printVersion(log)
}

func TestGetOperatorConfig(t *testing.T) {
	// Load the real bundled default images too: when getConfigDir() points at
	// a non-existent path, getOperatorConfig falls back to reading from the
	// "operatorconfig" directory shipped in the image, so several of the
	// error-path cases below still resolve real default images rather than
	// an empty struct.
	prodConfigBytes, err := os.ReadFile("operatorconfig/driverconfig/common/sidecar-images.yaml")
	if err != nil {
		t.Fatalf("failed to read operatorconfig/driverconfig/common/sidecar-images.yaml: %v", err)
	}
	var prodSidecarImages operatorutils.SidecarImagesConfig
	if err := yaml.Unmarshal(prodConfigBytes, &prodSidecarImages); err != nil {
		t.Fatalf("failed to unmarshal operatorconfig/driverconfig/common/sidecar-images.yaml: %v", err)
	}
	prodK8sConfig := prodSidecarImages.ResolveK8sImages("")

	tests := []struct {
		name                            string
		isOpenShift                     func(_ *zap.SugaredLogger) (bool, error)
		getKubeAPIServerVersion         func() (*version.Info, error)
		getConfigDir                    func() string
		getK8sPathFn                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string
		getK8sMinimumSupportedVersionFn func() string
		getK8sMaximumSupportedVersionFn func() string
		yamlUnmarshal                   func(data []byte, v interface{}, opts ...yaml.JSONOpt) error
		expectedConfig                  operatorutils.OperatorConfig
		wantErr                         bool
	}{
		{
			name:                    "Openshift environment",
			isOpenShift:             func(_ *zap.SugaredLogger) (bool, error) { return true, nil },
			getKubeAPIServerVersion: func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil },
			getConfigDir:            func() string { return "operatorconfig" },
			getK8sPathFn: func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
				return "/default.yaml"
			},
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     true,
				ConfigDirectory: "operatorconfig",
				K8sVersion:      prodK8sConfig,
			},
		},
		{
			name:                    "Kubernetes environment",
			isOpenShift:             func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion: func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil },
			getConfigDir:            func() string { return "operatorconfig" },
			getK8sPathFn: func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
				return "/default.yaml"
			},
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     false,
				ConfigDirectory: "operatorconfig",
				K8sVersion:      prodK8sConfig,
			},
		},
		{
			name:                    "Bad config directory",
			isOpenShift:             func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion: func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil },
			getConfigDir:            func() string { return "/bad/path/does/not/exist" },
			getK8sPathFn: func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
				return "/default.yaml"
			},
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     false,
				ConfigDirectory: "operatorconfig",
				K8sVersion:      prodK8sConfig,
			},
		},
		{
			name:                            "Fail get openshift (non-fatal) then fail version detection",
			isOpenShift:                     func(_ *zap.SugaredLogger) (bool, error) { return false, errors.New("error") },
			getKubeAPIServerVersion:         func() (*version.Info, error) { return nil, errors.New("version detection failed") },
			getConfigDir:                    func() string { return "/bad/path/does/not/exist" },
			getK8sPathFn:                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string { return "/default.yaml" },
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			wantErr:                         true,
			expectedConfig:                  operatorutils.OperatorConfig{},
		},
		{
			name:                            "Fail get kube api version",
			isOpenShift:                     func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion:         func() (*version.Info, error) { return nil, errors.New("version detection failed") },
			getConfigDir:                    func() string { return "/bad/path/does/not/exist" },
			getK8sPathFn:                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string { return "/default.yaml" },
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			wantErr:                         true,
			expectedConfig:                  operatorutils.OperatorConfig{},
		},
		{
			name:                            "Fail parse K8sMinimumSupportedVersion",
			isOpenShift:                     func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion:         func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil },
			getConfigDir:                    func() string { return "operatorconfig" },
			getK8sPathFn:                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string { return "/default.yaml" },
			getK8sMinimumSupportedVersionFn: func() string { return "not-a-float" },
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			wantErr:                         false,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     false,
				ConfigDirectory: "operatorconfig",
				K8sVersion:      prodK8sConfig,
			},
		},
		{
			name:                            "Fail parse K8sMaximumSupportedVersion",
			isOpenShift:                     func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion:         func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil },
			getConfigDir:                    func() string { return "operatorconfig" },
			getK8sPathFn:                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string { return "/default.yaml" },
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: func() string { return "not-a-float" },
			yamlUnmarshal:                   yaml.Unmarshal,
			wantErr:                         false,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     false,
				ConfigDirectory: "operatorconfig",
				K8sVersion:      prodK8sConfig,
			},
		},
		{
			name:                    "Fail parse kube version",
			isOpenShift:             func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion: func() (*version.Info, error) { return &version.Info{Major: "test", Minor: "test"}, nil },
			getConfigDir:            func() string { return "/bad/path/does/not/exist" },
			getK8sPathFn: func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
				return "/default.yaml"
			},
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: func() string { return "test" },
			yamlUnmarshal:                   yaml.Unmarshal,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     false,
				ConfigDirectory: "operatorconfig",
				K8sVersion:      prodK8sConfig,
			},
		},
		{
			name:                    "Fail yaml unmarshal",
			isOpenShift:             func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion: func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil },
			getConfigDir:            func() string { return "/bad/path/does/not/exist" },
			getK8sPathFn: func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
				return "/default.yaml"
			},
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: func() string { return "test" },
			yamlUnmarshal:                   func(_ []byte, _ interface{}, _ ...yaml.JSONOpt) error { return errors.New("error") },
			wantErr:                         true,
			expectedConfig: operatorutils.OperatorConfig{
				IsOpenShift:     false,
				ConfigDirectory: "operatorconfig",
				K8sVersion: operatorutils.K8sImagesConfig{
					Images: struct {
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
					}{},
				},
			},
		},
		{
			name:        "getKubeAPIServerVersion returns nil pointer (ECS01E-1835 regression test)",
			isOpenShift: func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion: func() (*version.Info, error) {
				return nil, errors.New("discovery client failed: broken aggregated APIService")
			},
			getConfigDir:                    func() string { return "operatorconfig" },
			getK8sPathFn:                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string { return "" },
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			wantErr:                         true,
			expectedConfig:                  operatorutils.OperatorConfig{},
		},
		{
			name:                            "getKubeAPIServerVersion returns (nil, nil) — defensive guard",
			isOpenShift:                     func(_ *zap.SugaredLogger) (bool, error) { return false, nil },
			getKubeAPIServerVersion:         func() (*version.Info, error) { return nil, nil },
			getConfigDir:                    func() string { return "operatorconfig" },
			getK8sPathFn:                    func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string { return "" },
			getK8sMinimumSupportedVersionFn: getK8sMinimumSupportedVersion,
			getK8sMaximumSupportedVersionFn: getK8sMaximumSupportedVersion,
			yamlUnmarshal:                   yaml.Unmarshal,
			wantErr:                         true,
			expectedConfig:                  operatorutils.OperatorConfig{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originalIsOpenShift := isOpenShift
			originalGetKubeAPIServerVersion := getKubeAPIServerVersion
			originalGetConfigDir := getConfigDir
			originalGetK8sPathFn := getk8sPathFn
			originalgetK8sMinimumSupportedVersion := getK8sMinimumSupportedVersion
			originalgetK8sMaximumSupportedVersion := getK8sMaximumSupportedVersion
			originalYamlUnmarshal := yamlUnmarshal
			defer func() {
				isOpenShift = originalIsOpenShift
				getKubeAPIServerVersion = originalGetKubeAPIServerVersion
				getConfigDir = originalGetConfigDir
				getk8sPathFn = originalGetK8sPathFn
				getK8sMinimumSupportedVersion = originalgetK8sMinimumSupportedVersion
				getK8sMaximumSupportedVersion = originalgetK8sMaximumSupportedVersion
				yamlUnmarshal = originalYamlUnmarshal
			}()

			isOpenShift = tt.isOpenShift
			getKubeAPIServerVersion = tt.getKubeAPIServerVersion
			getConfigDir = tt.getConfigDir
			getk8sPathFn = tt.getK8sPathFn
			getK8sMinimumSupportedVersion = tt.getK8sMinimumSupportedVersionFn
			getK8sMaximumSupportedVersion = tt.getK8sMaximumSupportedVersionFn
			yamlUnmarshal = tt.yamlUnmarshal

			// Create a logger
			logger, _ := zap.NewProduction()
			defer func() {
				_ = logger.Sync()
			}()
			sugar := logger.Sugar()

			// Call the function
			cfg, err := getOperatorConfig(sugar)

			// Assert the results
			if tt.wantErr {
				assert.NotNil(t, err)
			} else {
				assert.Equal(t, tt.expectedConfig, cfg)
			}
		})
	}
}

func TestIsOpenshift(t *testing.T) {
	// Create a fake kubeconfig and set the KUBECONFIG environment variable.
	err := k8s.CreateTempKubeconfig("./fake-kubeconfig")
	assert.NoError(t, err)
	_ = os.Setenv("KUBECONFIG", "./fake-kubeconfig")
	var log *zap.SugaredLogger
	var isOpenShiftResult bool
	isOpenShiftResult, _ = isOpenShift(log)
	if isOpenShiftResult != false {
		t.Errorf("IsOpenShift() = %v, want %v", isOpenShiftResult, true)
	}
}

func TestGetKubeAPIServerVersion(t *testing.T) {
	// Create a fake kubeconfig and set the KUBECONFIG environment variable.
	err := k8s.CreateTempKubeconfig("./fake-kubeconfig")
	assert.NoError(t, err)
	_ = os.Setenv("KUBECONFIG", "./fake-kubeconfig")
	_, err = getKubeAPIServerVersion()
	assert.NotNil(t, err)
}

func TestGetConfigDir(t *testing.T) {
	result := getConfigDir()
	assert.Equal(t, ConfigDir, result)
}

func TestNewManager(t *testing.T) {
	_, err := newManager(nil, manager.Options{})
	assert.NotNil(t, err)
}

func TestNewConfigOrDie(t *testing.T) {
	result := newConfigOrDie(&rest.Config{
		Host: "https://10.0.0.1:6443",
	})
	assert.NotNil(t, result)
}

func TestGetSetupWithManagerFn(t *testing.T) {
	r := &controllers.ContainerStorageModuleReconciler{}
	f := getSetupWithManagerFn(r)
	assert.NotNil(t, f)
}

func TestGetk8sPath(t *testing.T) {
	tests := []struct {
		name           string
		kubeVersion    string
		currentVersion string
		minVersion     string
		maxVersion     string
		expectedKey    string
	}{
		{
			name:           "Current version less than minimum",
			kubeVersion:    "1.32",
			currentVersion: "1.32",
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    "",
		},
		{
			name:           "Current version greater than maximum",
			kubeVersion:    "1.38",
			currentVersion: "1.38",
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    K8sMaximumSupportedVersion,
		},
		{
			name:           "Current version within range - 1.37",
			kubeVersion:    "1.37",
			currentVersion: "1.37",
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    "1.37",
		},
		{
			name:           "Current version within range - 1.36",
			kubeVersion:    "1.36",
			currentVersion: "1.36",
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    "1.36",
		},
		{
			name:           "Current version less than minimum - 1.34",
			kubeVersion:    "1.34",
			currentVersion: "1.34",
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    "",
		},
		{
			name:           "Current version within range - 1.35",
			kubeVersion:    "1.35",
			currentVersion: "1.35",
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    "1.35",
		},
		{
			name:           "Current version exactly at minimum",
			kubeVersion:    K8sMinimumSupportedVersion,
			currentVersion: K8sMinimumSupportedVersion,
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    K8sMinimumSupportedVersion,
		},
		{
			name:           "Current version exactly at maximum",
			kubeVersion:    K8sMaximumSupportedVersion,
			currentVersion: K8sMaximumSupportedVersion,
			minVersion:     K8sMinimumSupportedVersion,
			maxVersion:     K8sMaximumSupportedVersion,
			expectedKey:    K8sMaximumSupportedVersion,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a logger
			logger, _ := zap.NewProduction()
			defer func() {
				_ = logger.Sync()
			}()
			sugar := logger.Sugar()

			// Convert string versions to floats for the function call
			currentVersion, _ := strconv.ParseFloat(tt.currentVersion, 64)
			minVersion, _ := strconv.ParseFloat(tt.minVersion, 64)
			maxVersion, _ := strconv.ParseFloat(tt.maxVersion, 64)

			// Call the function
			actualKey := getk8sPathFn(sugar, tt.kubeVersion, currentVersion, minVersion, maxVersion)

			// Assert the results
			assert.Equal(t, tt.expectedKey, actualKey)
		})
	}
}

var mainCh = make(chan struct{})

func TestMain(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalSetupSignalHandler := setupSignalHandler
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		setupSignalHandler = originalSetupSignalHandler
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return nil
		}
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	setupSignalHandler = func() context.Context {
		return context.Background()
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}

	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return &mockManager{
			Cluster: &mockCluster{},
			startFn: func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 1*time.Second)
				defer cancel()

				<-ctx.Done()
				return nil
			},
			addHealthzCheckFn: func(_ string, _ healthz.Checker) error {
				return nil
			},
			addReadyzCheckFn: func(_ string, _ healthz.Checker) error {
				return nil
			},
		}, nil
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	getClusterID = func(_ kubernetes.Interface) string {
		return "test-cluster-id"
	}

	go func() {
		main()
		mainCh <- struct{}{}
	}()

	<-mainCh
}

func TestMainGetOperatorConfigError(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalSetupSignalHandler := setupSignalHandler
	originalYamlUnmarshal := yamlUnmarshal
	originalOsExit := osExit
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		setupSignalHandler = originalSetupSignalHandler
		yamlUnmarshal = originalYamlUnmarshal
		osExit = originalOsExit
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getClusterID = func(_ kubernetes.Interface) string { return "test-cluster-id" }
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return nil
		}
	}

	osExitCalled := make(chan struct{})
	osExit = func(_ int) {
		osExitCalled <- struct{}{}
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	yamlUnmarshal = func(_ []byte, _ interface{}, _ ...yaml.JSONOpt) error {
		return errors.New("error")
	}

	setupSignalHandler = func() context.Context {
		return context.Background()
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}

	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return &mockManager{
			Cluster: &mockCluster{},
			startFn: func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 1*time.Second)
				defer cancel()

				<-ctx.Done()
				return nil
			},
			addHealthzCheckFn: func(_ string, _ healthz.Checker) error {
				return nil
			},
			addReadyzCheckFn: func(_ string, _ healthz.Checker) error {
				return nil
			},
		}, nil
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	go func() {
		main()
	}()

	<-osExitCalled
}

func TestMainNewManagerError(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalSetupSignalHandler := setupSignalHandler
	originalOsExit := osExit
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		setupSignalHandler = originalSetupSignalHandler
		osExit = originalOsExit
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getClusterID = func(_ kubernetes.Interface) string { return "test-cluster-id" }
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return nil
		}
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	osExitCalled := make(chan struct{})
	osExit = func(_ int) {
		osExitCalled <- struct{}{}
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}

	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return nil, errors.New("error")
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	go func() {
		main()
	}()

	<-osExitCalled
}

func TestMainSetupWithManagerError(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalOsExit := osExit
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		osExit = originalOsExit
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getClusterID = func(_ kubernetes.Interface) string { return "test-cluster-id" }
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return errors.New("error")
		}
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}
	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	osExitCalled := make(chan struct{})
	osExit = func(_ int) {
		osExitCalled <- struct{}{}
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return &mockManager{
			Cluster: &mockCluster{},
		}, nil
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	go func() {
		main()
	}()

	<-osExitCalled
}

func TestMainAddHealthzCheckError(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalOsExit := osExit
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalGetControllerWatchCh := getControllerWatchCh
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		osExit = originalOsExit
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		getControllerWatchCh = originalGetControllerWatchCh
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getClusterID = func(_ kubernetes.Interface) string { return "test-cluster-id" }
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return nil
		}
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}
	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	osExitCalled := make(chan struct{})
	osExit = func(_ int) {
		osExitCalled <- struct{}{}
	}

	getControllerWatchCh = func() chan struct{} {
		return make(chan struct{})
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return &mockManager{
			Cluster:           &mockCluster{},
			addHealthzCheckFn: func(_ string, _ healthz.Checker) error { return errors.New("error") },
		}, nil
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	go func() {
		main()
	}()

	<-osExitCalled
}

func TestMainAddReadyzCheckError(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalOsExit := osExit
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalGetControllerWatchCh := getControllerWatchCh
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		osExit = originalOsExit
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		getControllerWatchCh = originalGetControllerWatchCh
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getClusterID = func(_ kubernetes.Interface) string { return "test-cluster-id" }
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return nil
		}
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}
	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	osExitCalled := make(chan struct{})
	osExit = func(_ int) {
		osExitCalled <- struct{}{}
	}

	getControllerWatchCh = func() chan struct{} {
		return make(chan struct{})
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return &mockManager{
			Cluster:           &mockCluster{},
			addHealthzCheckFn: func(_ string, _ healthz.Checker) error { return nil },
			addReadyzCheckFn:  func(_ string, _ healthz.Checker) error { return errors.New("error") },
		}, nil
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	go func() {
		main()
	}()

	<-osExitCalled
}

func TestMainStartError(_ *testing.T) {
	originalIsOpenShift := isOpenShift
	originalGetKubeAPIServerVersion := getKubeAPIServerVersion
	originalGetConfigDir := getConfigDir
	originalGetK8sPathFn := getk8sPathFn
	originalgetSetupWithManagerFn := getSetupWithManagerFn
	originalOsExit := osExit
	originalInitFlags := initFlags
	originalInitZapFlags := initZapFlags
	originalGetControllerWatchCh := getControllerWatchCh
	originalSetupSignalHandler := setupSignalHandler
	originalGetClusterID := getClusterID
	defer func() {
		isOpenShift = originalIsOpenShift
		getKubeAPIServerVersion = originalGetKubeAPIServerVersion
		getConfigDir = originalGetConfigDir
		getk8sPathFn = originalGetK8sPathFn
		getSetupWithManagerFn = originalgetSetupWithManagerFn
		osExit = originalOsExit
		initFlags = originalInitFlags
		initZapFlags = originalInitZapFlags
		getControllerWatchCh = originalGetControllerWatchCh
		setupSignalHandler = originalSetupSignalHandler
		getClusterID = originalGetClusterID
	}()

	isOpenShift = func(_ *zap.SugaredLogger) (bool, error) { return true, nil }
	getKubeAPIServerVersion = func() (*version.Info, error) { return &version.Info{Major: "1", Minor: "31"}, nil }
	getConfigDir = func() string { return "operatorconfig" }
	getk8sPathFn = func(_ *zap.SugaredLogger, _ string, _, _, _ float64) string {
		return "/default.yaml"
	}
	getClusterID = func(_ kubernetes.Interface) string { return "test-cluster-id" }
	getSetupWithManagerFn = func(_ *controllers.ContainerStorageModuleReconciler) func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
		return func(_ ctrl.Manager, _ workqueue.TypedRateLimiter[reconcile.Request], _ int) error {
			return nil
		}
	}

	setupSignalHandler = func() context.Context {
		return context.Background()
	}

	initZapFlags = func() crzap.Options {
		return crzap.Options{}
	}
	initFlags = func() crzap.Options {
		LEEnabled := false
		secureMetricsEnabled := true
		metricsBindAddress := ":8082"
		healthProbeBindAddress := ":8081"
		flags.metricsBindAddress = &metricsBindAddress
		flags.healthProbeBindAddress = &healthProbeBindAddress
		flags.leaderElect = &LEEnabled
		flags.secureMetrics = &secureMetricsEnabled
		opts := initZapFlags()
		return opts
	}

	osExitCalled := make(chan struct{})
	osExit = func(_ int) {
		osExitCalled <- struct{}{}
	}

	getControllerWatchCh = func() chan struct{} {
		return make(chan struct{})
	}

	getConfigOrDie = func() *rest.Config {
		return &rest.Config{
			Host: "https://127.0.0.1:6443",
		}
	}

	newManager = func(_ *rest.Config, _ manager.Options) (manager.Manager, error) {
		return &mockManager{
			Cluster:           &mockCluster{},
			addHealthzCheckFn: func(_ string, _ healthz.Checker) error { return nil },
			addReadyzCheckFn:  func(_ string, _ healthz.Checker) error { return nil },
			startFn:           func(_ context.Context) error { return errors.New("error") },
		}, nil
	}

	newConfigOrDie = func(_ *rest.Config) *kubernetes.Clientset {
		return &kubernetes.Clientset{}
	}

	go func() {
		main()
	}()

	<-osExitCalled
}

func TestInitFlags(t *testing.T) {
	opts := initFlags()
	// Should be set to true
	devFlag := opts.Development
	assert.Equal(t, true, devFlag)
}

type mockManager struct {
	cluster.Cluster
	startFn           func(ctx context.Context) error
	addHealthzCheckFn func(name string, check healthz.Checker) error
	addReadyzCheckFn  func(name string, check healthz.Checker) error
}

func (m *mockManager) Add(_ manager.Runnable) error {
	return nil
}

func (m *mockManager) Elected() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func (m *mockManager) AddMetricsServerExtraHandler(_ string, _ http.Handler) error {
	return nil
}

func (m *mockManager) AddHealthzCheck(name string, check healthz.Checker) error {
	return m.addHealthzCheckFn(name, check)
}

func (m *mockManager) AddReadyzCheck(name string, check healthz.Checker) error {
	return m.addReadyzCheckFn(name, check)
}

func (m *mockManager) Start(ctx context.Context) error {
	return m.startFn(ctx)
}

func (m *mockManager) GetWebhookServer() webhook.Server {
	return nil
}

func (m *mockManager) GetLogger() logr.Logger {
	return logr.Discard()
}

func (m *mockManager) GetControllerOptions() config.Controller {
	return config.Controller{}
}

func (m *mockManager) GetConverterRegistry() conversion.Registry {
	return nil
}

type mockCluster struct{}

func (m *mockCluster) GetHTTPClient() *http.Client {
	return &http.Client{}
}

func (m *mockCluster) GetConfig() *rest.Config {
	return &rest.Config{}
}

func (m *mockCluster) GetCache() cache.Cache {
	return nil
}

func (m *mockCluster) GetScheme() *k8sruntime.Scheme {
	return &k8sruntime.Scheme{}
}

func (m *mockCluster) GetClient() client.Client {
	return fake.NewFakeClient()
}

func (m *mockCluster) GetFieldIndexer() client.FieldIndexer {
	return nil
}

func (m *mockCluster) GetEventRecorderFor(_ string) record.EventRecorder {
	return nil
}

func (m *mockCluster) GetEventRecorder(_ string) crrecorder.EventRecorder {
	return nil
}

func (m *mockCluster) GetRESTMapper() meta.RESTMapper {
	return nil
}

func (m *mockCluster) GetAPIReader() client.Reader {
	return nil
}

func (m *mockCluster) Start(_ context.Context) error {
	return nil
}

func TestGetK8sMinimumSupportedVersion(t *testing.T) {
	tests := []struct {
		name     string
		expected string
	}{
		{
			name:     "Returns minimum supported version",
			expected: K8sMinimumSupportedVersion,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getK8sMinimumSupportedVersion()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGetK8sMaximumSupportedVersion(t *testing.T) {
	tests := []struct {
		name     string
		expected string
	}{
		{
			name:     "Returns maximum supported version",
			expected: K8sMaximumSupportedVersion,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getK8sMaximumSupportedVersion()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func denyBinding(policyName string) *admissionv1.ValidatingAdmissionPolicyBinding {
	return &admissionv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: policyName + "-binding"},
		Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        policyName,
			ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny},
		},
	}
}

func TestCheckAuthzBoundaryPolicyAtStartup(t *testing.T) {
	policy := func(expression string) *admissionv1.ValidatingAdmissionPolicy {
		return &admissionv1.ValidatingAdmissionPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: operatorutils.AuthzBoundaryPolicyName},
			Spec: admissionv1.ValidatingAdmissionPolicySpec{
				MatchConditions: []admissionv1.MatchCondition{
					{Name: operatorutils.AuthzBoundaryExclusionConditionName, Expression: expression},
				},
			},
		}
	}
	const defaultExclusion = "request.userInfo.username != 'system:serviceaccount:dell-csm-operator:dell-csm-operator-manager-service-account'"

	tests := []struct {
		name      string
		client    kubernetes.Interface
		namespace string
		wantLevel zapcore.Level
		wantMsg   string
		openShift bool
	}{
		{"policy missing warns", k8sfake.NewSimpleClientset(), "dell-csm-operator", zapcore.WarnLevel, "NOT installed", false},
		{"exclusion for another namespace warns", k8sfake.NewSimpleClientset(policy(defaultExclusion), denyBinding(operatorutils.AuthzBoundaryPolicyName)), "openshift-operators", zapcore.WarnLevel, "does not exclude a ServiceAccount in the operator namespace", false},
		{"policy without exclusion condition warns", k8sfake.NewSimpleClientset(&admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: operatorutils.AuthzBoundaryPolicyName}}, denyBinding(operatorutils.AuthzBoundaryPolicyName)), "dell-csm-operator", zapcore.WarnLevel, "does not exclude a ServiceAccount in the operator namespace", false},
		{"matching exclusion is informational", k8sfake.NewSimpleClientset(policy(defaultExclusion), denyBinding(operatorutils.AuthzBoundaryPolicyName)), "dell-csm-operator", zapcore.InfoLevel, "is present", false},
		{"policy without a binding warns that it is not enforced", k8sfake.NewSimpleClientset(policy(defaultExclusion)), "dell-csm-operator", zapcore.WarnLevel, "NOT enforced", false},
		{"openshift overlay policy without a binding warns", k8sfake.NewSimpleClientset(policy(defaultExclusion), denyBinding(operatorutils.AuthzBoundaryPolicyName), &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: operatorutils.AuthzBoundaryOCPPolicyName}}), "dell-csm-operator", zapcore.WarnLevel, "NOT enforced", true},
		{"unverifiable policy is informational", nil, "dell-csm-operator", zapcore.InfoLevel, "could not verify", false},
		{"openshift without overlay policy warns", k8sfake.NewSimpleClientset(policy(defaultExclusion), denyBinding(operatorutils.AuthzBoundaryPolicyName)), "dell-csm-operator", zapcore.WarnLevel, "OpenShift authorization-boundary", true},
		{"openshift with both policies is informational", k8sfake.NewSimpleClientset(policy(defaultExclusion), denyBinding(operatorutils.AuthzBoundaryPolicyName), &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: operatorutils.AuthzBoundaryOCPPolicyName}}, denyBinding(operatorutils.AuthzBoundaryOCPPolicyName)), "dell-csm-operator", zapcore.InfoLevel, "is present", true},
		{"overlay policy is not required off openshift", k8sfake.NewSimpleClientset(policy(defaultExclusion), denyBinding(operatorutils.AuthzBoundaryPolicyName)), "dell-csm-operator", zapcore.InfoLevel, "is present", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.InfoLevel)
			checkAuthzBoundaryPolicyAtStartup(context.Background(), zap.New(core).Sugar(), tt.client, tt.namespace, tt.openShift)

			entries := logs.All()
			if assert.Len(t, entries, 1) {
				assert.Equal(t, tt.wantLevel, entries[0].Level)
				assert.Contains(t, entries[0].Message, tt.wantMsg)
			}
		})
	}
}
