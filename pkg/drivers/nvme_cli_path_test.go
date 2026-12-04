//  Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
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
	"strings"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	operatorutils "github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/dell/csm-operator/pkg/version"
	shared "github.com/dell/csm-operator/tests/sharedutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	acorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	ctrlClientFake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

// nvmeCLIPathEnvName is spelled out here rather than reusing the production constant so the
// tests pin the externally visible contract shared with the Helm charts and the drivers.
const nvmeCLIPathEnvName = "X_CSI_NVME_CLI_PATH"

type nvmeCLIDriver struct {
	name   string
	driver csmv1.DriverType
	dir    string
	newCR  func() csmv1.ContainerStorageModule
}

var nvmeCLIDrivers = []nvmeCLIDriver{
	{"powerflex", csmv1.PowerFlex, "powerflex", func() csmv1.ContainerStorageModule { return csmForPowerFlex("nvme-cli-path") }},
	{"powerstore", csmv1.PowerStore, "powerstore", func() csmv1.ContainerStorageModule {
		return csmWithPowerstore(csmv1.PowerStore, shared.PStoreConfigVersion)
	}},
	{"powermax", csmv1.PowerMax, "powermax", func() csmv1.ContainerStorageModule {
		return csmWithPowermax(csmv1.PowerMax, shared.PmaxConfigVersion)
	}},
}

// nvmeCLIConfigs covers the shipped templates and the unit-test template copies.
var nvmeCLIConfigs = []struct {
	name string
	cfg  operatorutils.OperatorConfig
}{
	{"operatorconfig", configForVersionChecks},
	{"tests/config", config},
}

func withNodeEnvs(cr csmv1.ContainerStorageModule, envs ...corev1.EnvVar) csmv1.ContainerStorageModule {
	if cr.Spec.Driver.Node == nil {
		cr.Spec.Driver.Node = &csmv1.ContainerTemplate{}
	}
	cr.Spec.Driver.Node.Envs = append(append([]corev1.EnvVar{}, cr.Spec.Driver.Node.Envs...), envs...)
	return cr
}

// nvmeCLIEntries returns the X_CSI_NVME_CLI_PATH entries per container name.
func nvmeCLIEntries(containers []acorev1.ContainerApplyConfiguration) map[string][]acorev1.EnvVarApplyConfiguration {
	res := map[string][]acorev1.EnvVarApplyConfiguration{}
	for _, c := range containers {
		for _, e := range c.Env {
			if e.Name != nil && *e.Name == nvmeCLIPathEnvName {
				res[*c.Name] = append(res[*c.Name], e)
			}
		}
	}
	return res
}

func renderNodeNVMeCLIEntries(t *testing.T, cr csmv1.ContainerStorageModule, cfg operatorutils.OperatorConfig, driver csmv1.DriverType) map[string][]acorev1.EnvVarApplyConfiguration {
	t.Helper()
	node, err := GetNode(context.Background(), cr, cfg, driver, "node.yaml", ctrlClientFake.NewClientBuilder().Build(), operatorutils.VersionSpec{})
	require.NoError(t, err)
	spec := node.DaemonSetApplyConfig.Spec.Template.Spec
	return nvmeCLIEntries(append(append([]acorev1.ContainerApplyConfiguration{}, spec.Containers...), spec.InitContainers...))
}

func envValue(e acorev1.EnvVarApplyConfiguration) string {
	if e.Value == nil {
		return "<nil>"
	}
	return *e.Value
}

func TestGetNodeNVMeCLIPath(t *testing.T) {
	tests := []struct {
		name string
		envs []corev1.EnvVar
		want string // "" means the variable must be absent
	}{
		{"configured path", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/opt/nvme-cli/nvme"}}, "/opt/nvme-cli/nvme"},
		{"absent entry", nil, ""},
		{"empty value", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: ""}}, ""},
		{"whitespace value", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "   "}}, ""},
	}
	for _, c := range nvmeCLIConfigs {
		for _, d := range nvmeCLIDrivers {
			for _, tc := range tests {
				t.Run(c.name+"/"+d.name+"/"+tc.name, func(t *testing.T) {
					entries := renderNodeNVMeCLIEntries(t, withNodeEnvs(d.newCR(), tc.envs...), c.cfg, d.driver)

					if tc.want == "" {
						assert.Empty(t, entries, "%s must be absent from every node container", nvmeCLIPathEnvName)
						return
					}
					// Exactly one entry, only on the driver container, with the same shape the
					// Helm charts render: {name: X_CSI_NVME_CLI_PATH, value: <path>}.
					if assert.Len(t, entries, 1) && assert.Len(t, entries["driver"], 1) {
						e := entries["driver"][0]
						assert.Equal(t, tc.want, envValue(e))
						assert.Nil(t, e.ValueFrom)
					}
				})
			}
		}
	}
}

func TestGetNodeNVMeCLIPathUpdate(t *testing.T) {
	for _, d := range nvmeCLIDrivers {
		t.Run(d.name, func(t *testing.T) {
			first := renderNodeNVMeCLIEntries(t, withNodeEnvs(d.newCR(), corev1.EnvVar{Name: nvmeCLIPathEnvName, Value: "/opt/a/nvme"}), configForVersionChecks, d.driver)
			updated := renderNodeNVMeCLIEntries(t, withNodeEnvs(d.newCR(), corev1.EnvVar{Name: nvmeCLIPathEnvName, Value: "/opt/b/nvme"}), configForVersionChecks, d.driver)
			removed := renderNodeNVMeCLIEntries(t, d.newCR(), configForVersionChecks, d.driver)

			if assert.Len(t, first["driver"], 1) && assert.Len(t, updated["driver"], 1) {
				assert.Equal(t, "/opt/a/nvme", envValue(first["driver"][0]))
				assert.Equal(t, "/opt/b/nvme", envValue(updated["driver"][0]), "an updated CR must change the DaemonSet pod template, which rolls the node pods")
			}
			assert.Empty(t, removed, "removing the CR entry must remove the variable from the DaemonSet")
		})
	}
}

func TestGetControllerNVMeCLIPathUnchanged(t *testing.T) {
	env := corev1.EnvVar{Name: nvmeCLIPathEnvName, Value: "/opt/nvme-cli/nvme"}
	for _, c := range nvmeCLIConfigs {
		for _, d := range nvmeCLIDrivers {
			t.Run(c.name+"/"+d.name, func(t *testing.T) {
				cr := withNodeEnvs(d.newCR(), env)
				if cr.Spec.Driver.Controller == nil {
					cr.Spec.Driver.Controller = &csmv1.ContainerTemplate{}
				}
				cr.Spec.Driver.Controller.Envs = append(cr.Spec.Driver.Controller.Envs, env)

				ctrl, err := GetController(context.Background(), cr, c.cfg, d.driver, operatorutils.VersionSpec{})
				require.NoError(t, err)
				spec := ctrl.Deployment.Spec.Template.Spec
				assert.Empty(t, nvmeCLIEntries(append(append([]acorev1.ContainerApplyConfiguration{}, spec.Containers...), spec.InitContainers...)))
			})
		}
	}
}

func TestNVMeCLIPathOperatorTemplates(t *testing.T) {
	entry := "- name: " + nvmeCLIPathEnvName + "\n"
	for _, root := range []string{"../../operatorconfig", "../../tests/config"} {
		for _, d := range nvmeCLIDrivers {
			t.Run(root+"/"+d.name, func(t *testing.T) {
				read := func(version, file string) string {
					b, err := os.ReadFile(filepath.Join(root, "driverconfig", d.dir, version, file))
					require.NoError(t, err)
					return string(b)
				}
				assert.Equal(t, 1, strings.Count(read("v2.19.0", "node.yaml"), entry), "v2.19.0 node template must declare the variable once")
				assert.NotContains(t, read("v2.19.0", "controller.yaml"), nvmeCLIPathEnvName)
				assert.NotContains(t, read("v2.18.0", "node.yaml"), nvmeCLIPathEnvName, "v2.18.0 must stay unchanged")
				assert.NotContains(t, read("v2.18.0", "controller.yaml"), nvmeCLIPathEnvName, "v2.18.0 must stay unchanged")
			})
		}
	}
}

func TestNVMeCLIPathSampleCRs(t *testing.T) {
	load := func(t *testing.T, path string) csmv1.ContainerStorageModule {
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		var cr csmv1.ContainerStorageModule
		require.NoError(t, yaml.Unmarshal(b, &cr))
		return cr
	}
	names := func(envs []corev1.EnvVar) map[string]corev1.EnvVar {
		res := map[string]corev1.EnvVar{}
		for _, e := range envs {
			res[e.Name] = e
		}
		return res
	}
	releases, err := version.Load("../../operatorconfig/common/csm-releases.yaml")
	require.NoError(t, err)
	latestRelease := releases.CSMVersion(version.Latest)
	previousRelease := releases.CSMVersion(version.NMinusOne)
	require.NotEmpty(t, latestRelease, "latest supported CSM release should be available")
	require.NotEmpty(t, previousRelease, "previous supported CSM release should be available")

	for _, d := range nvmeCLIDrivers {
		for _, path := range []string{
			filepath.Join("../../samples", latestRelease, "drivers", d.dir, "storage_csm_"+d.dir+".yaml"),
			"../../config/samples/storage_csm_" + d.dir + ".yaml",
		} {
			t.Run(path, func(t *testing.T) {
				cr := load(t, path)
				require.NotNil(t, cr.Spec.Driver.Node)
				env, ok := names(cr.Spec.Driver.Node.Envs)[nvmeCLIPathEnvName]
				assert.True(t, ok, "sample must document %s in spec.driver.node.envs", nvmeCLIPathEnvName)
				assert.Empty(t, env.Value, "the sample default must preserve default path resolution")
				if cr.Spec.Driver.Controller != nil {
					assert.NotContains(t, names(cr.Spec.Driver.Controller.Envs), nvmeCLIPathEnvName)
				}
			})
		}
		previousSample := filepath.Join("../../samples", previousRelease, "drivers", d.dir, "storage_csm_"+d.dir+".yaml")
		t.Run(previousRelease+"/"+d.name+" unchanged", func(t *testing.T) {
			b, err := os.ReadFile(previousSample)
			if os.IsNotExist(err) {
				t.Skipf("previous release sample %s was replaced by a patch release", previousSample)
			}
			require.NoError(t, err)
			assert.NotContains(t, string(b), nvmeCLIPathEnvName)
		})
	}
}

// powerFlexCRWithNVMeCLIPath builds a PowerFlex CR carrying the given configured path.
func powerFlexCRWithNVMeCLIPath(value string) csmv1.ContainerStorageModule {
	cr := csmv1.ContainerStorageModule{}
	cr.Spec.Driver.CSIDriverType = csmv1.PowerFlex
	cr.Spec.Driver.Node = &csmv1.ContainerTemplate{Envs: []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: value}}}
	return cr
}

func TestValidateNVMeCLIPath(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"empty", ""},
		{"whitespace", "   "},
		{"relative", "bin/nvme"},
		{"default sbin", "/usr/local/sbin/nvme"},
		{"custom subdirectory", "/opt/nvme-cli/nvme"},
		{"deep subdirectory", "/home/pstore_nvme/bin/nvme"},
	} {
		t.Run("powerflex accepted/"+tc.name, func(t *testing.T) {
			assert.NoError(t, ValidateNVMeCLIPath(powerFlexCRWithNVMeCLIPath(tc.value)))
		})
	}

	t.Run("powerflex accepted/no node section", func(t *testing.T) {
		cr := csmv1.ContainerStorageModule{}
		cr.Spec.Driver.CSIDriverType = csmv1.PowerFlex
		assert.NoError(t, ValidateNVMeCLIPath(cr))
	})

	hostRootValues := []struct{ name, value string }{
		{"host root", "/nvme"},
		{"host root with redundant separators", "//nvme"},
		{"host root with trailing slash", "/nvme/"},
	}
	for _, tc := range hostRootValues {
		t.Run("powerflex rejected/"+tc.name, func(t *testing.T) {
			err := ValidateNVMeCLIPath(powerFlexCRWithNVMeCLIPath(tc.value))

			require.Error(t, err, "a host-root path must be refused, not silently mounted")
			assert.Equal(t,
				fmt.Sprintf(`X_CSI_NVME_CLI_PATH %q is not supported: the nvme-cli binary must be in a subdirectory, not directly under the host root (/); mounting / would expose the whole host filesystem. Example: /opt/nvme-cli/nvme`, tc.value),
				err.Error(),
			)
		})
	}

	// PowerStore and PowerMax mount the whole host filesystem at /noderoot, so a host-root
	// path needs no extra volume there and must not be rejected.
	for _, driver := range []csmv1.DriverType{csmv1.PowerStore, csmv1.PowerMax} {
		for _, tc := range hostRootValues {
			t.Run(string(driver)+" unaffected/"+tc.name, func(t *testing.T) {
				cr := powerFlexCRWithNVMeCLIPath(tc.value)
				cr.Spec.Driver.CSIDriverType = driver
				assert.NoError(t, ValidateNVMeCLIPath(cr), "the host-root rule is PowerFlex-only")
			})
		}
	}
}

func TestGetNodeHostRootNVMeCLIPathIsPowerFlexOnly(t *testing.T) {
	for _, c := range nvmeCLIConfigs {
		for _, d := range nvmeCLIDrivers {
			t.Run(c.name+"/"+d.name, func(t *testing.T) {
				cr := withNodeEnvs(d.newCR(), corev1.EnvVar{Name: nvmeCLIPathEnvName, Value: "/nvme"})

				node, err := GetNode(context.Background(), cr, c.cfg, d.driver, "node.yaml", ctrlClientFake.NewClientBuilder().Build(), operatorutils.VersionSpec{})

				if d.driver != csmv1.PowerFlex {
					require.NoError(t, err, "only PowerFlex rejects a host-root path")
					require.NotNil(t, node)
					entries := nvmeCLIEntries(node.DaemonSetApplyConfig.Spec.Template.Spec.Containers)
					if assert.Len(t, entries["driver"], 1) {
						assert.Equal(t, "/nvme", envValue(entries["driver"][0]), "the value still reaches the driver")
					}
					return
				}
				require.Error(t, err, "PowerFlex reconciliation must fail instead of rendering a host-root mount")
				assert.Nil(t, node)
				assert.Equal(t,
					`X_CSI_NVME_CLI_PATH "/nvme" is not supported: the nvme-cli binary must be in a subdirectory, not directly under the host root (/); mounting / would expose the whole host filesystem. Example: /opt/nvme-cli/nvme`,
					err.Error(),
				)
			})
		}
	}
}

func TestGetNVMeCLIHostDir(t *testing.T) {
	tests := []struct {
		name   string
		common []corev1.EnvVar
		node   []corev1.EnvVar
		want   string
	}{
		{"unset", nil, nil, ""},
		{"empty", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: ""}}, ""},
		{"whitespace", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "  "}}, ""},
		{"relative", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "bin/nvme"}}, ""},
		{"root dir", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/nvme"}}, ""},
		{"root dir with redundant separators", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "//nvme"}}, ""},
		{"/sbin", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/sbin/nvme"}}, ""},
		{"/usr/sbin", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/usr/sbin/nvme"}}, ""},
		{"/usr/local/sbin", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/usr/local/sbin/nvme"}}, ""},
		{"custom node", nil, []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/home/pstore_nvme/nvme"}}, "/home/pstore_nvme"},
		{"common only is ignored", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/opt/nvme-cli/nvme"}}, nil, ""},
		{
			"node overrides common",
			[]corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/opt/a/nvme"}},
			[]corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/opt/b/nvme"}},
			"/opt/b",
		},
		{
			"empty node with common set",
			[]corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/opt/a/nvme"}},
			[]corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: ""}},
			"",
		},
		{
			"last node entry wins",
			nil,
			[]corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/opt/a/nvme"}, {Name: nvmeCLIPathEnvName, Value: "/opt/b/nvme"}},
			"/opt/b",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cr := csmv1.ContainerStorageModule{}
			if tc.common != nil {
				cr.Spec.Driver.Common = &csmv1.ContainerTemplate{Envs: tc.common}
			}
			if tc.node != nil {
				cr.Spec.Driver.Node = &csmv1.ContainerTemplate{Envs: tc.node}
			}
			assert.Equal(t, tc.want, GetNVMeCLIHostDir(cr))
		})
	}
}

func TestGetNodePowerFlexNVMeCLIVolume(t *testing.T) {
	tests := []struct {
		name    string
		envs    []corev1.EnvVar
		wantDir string // "" means the volume and mount must be absent
	}{
		{"unset", nil, ""},
		{"empty", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: ""}}, ""},
		{"default sbin dir", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/usr/local/sbin/nvme"}}, ""},
		{"custom dir", []corev1.EnvVar{{Name: nvmeCLIPathEnvName, Value: "/home/pstore_nvme/nvme"}}, "/home/pstore_nvme"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cr := withNodeEnvs(csmForPowerFlex("nvme-cli-path"), tc.envs...)
			node, err := GetNode(context.Background(), cr, configForVersionChecks, csmv1.PowerFlex, "node.yaml", ctrlClientFake.NewClientBuilder().Build(), operatorutils.VersionSpec{})
			require.NoError(t, err)
			spec := node.DaemonSetApplyConfig.Spec.Template.Spec

			for _, v := range spec.Volumes {
				if v.HostPath != nil && v.HostPath.Path != nil {
					assert.NotContains(t, *v.HostPath.Path, "<"+nvmeCLIPathEnvName+">", "placeholder must never reach the DaemonSet")
					assert.NotEqual(t, "/", *v.HostPath.Path, "PowerFlex composes /noderoot from narrow mounts and must never mount the host root")
				}
			}

			var hostPath, mountPath string
			for _, v := range spec.Volumes {
				if v.Name != nil && *v.Name == PowerFlexNVMeCLIVolume {
					hostPath = *v.HostPath.Path
				}
			}
			mountPaths := map[string]int{}
			for _, c := range spec.Containers {
				for _, m := range c.VolumeMounts {
					assert.NotContains(t, *m.MountPath, "<"+nvmeCLIPathEnvName+">")
					if *c.Name == "driver" {
						mountPaths[*m.MountPath]++
						if *m.Name == PowerFlexNVMeCLIVolume {
							mountPath = *m.MountPath
						}
					}
				}
			}
			for p, n := range mountPaths {
				assert.Equal(t, 1, n, "duplicate mountPath %s in driver container", p)
			}

			if tc.wantDir == "" {
				assert.Empty(t, hostPath, "%s volume must be removed", PowerFlexNVMeCLIVolume)
				assert.Empty(t, mountPath, "%s mount must be removed", PowerFlexNVMeCLIVolume)
				return
			}
			assert.Equal(t, tc.wantDir, hostPath)
			assert.Equal(t, "/noderoot"+tc.wantDir, mountPath)
		})
	}
}

func TestDropEmptyEnv(t *testing.T) {
	str := func(s string) *string { return &s }
	field := "spec.nodeName"
	envs := []acorev1.EnvVarApplyConfiguration{
		{Name: str("KEEP_ME"), Value: str("")},
		{Name: str(nvmeCLIPathEnvName), Value: nil},
		{Name: str(nvmeCLIPathEnvName), Value: str(" ")},
		{Name: str(nvmeCLIPathEnvName), Value: str("/opt/nvme")},
		{Name: str(nvmeCLIPathEnvName), ValueFrom: &acorev1.EnvVarSourceApplyConfiguration{
			FieldRef: &acorev1.ObjectFieldSelectorApplyConfiguration{FieldPath: &field},
		}},
		{Name: nil},
	}

	got := dropEmptyEnv(envs, CsiNVMeCLIPath)

	if assert.Len(t, got, 4) {
		assert.Equal(t, "KEEP_ME", *got[0].Name, "other empty variables are untouched")
		assert.Equal(t, "/opt/nvme", *got[1].Value)
		assert.NotNil(t, got[2].ValueFrom, "valueFrom entries are never dropped")
		assert.Nil(t, got[3].Name)
	}
}
