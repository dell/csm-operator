// Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//      http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package steps

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dell/csm-operator/pkg/version"
	goYAML "gopkg.in/yaml.v3"
	"sigs.k8s.io/yaml"
)

const (
	csmImagesFilename         = "csm-images.yaml"
	csmImagesBaselineFilename = "csm-images-baseline.yaml"
	cmSidecarsOnlyFilename    = "cm-sidecars-only.yaml"
	csmImagesMissingFilename  = "csm-images-missing-version.yaml"
	csmImagesPartialFilename  = "csm-images-partial-podmon.yaml"
	csmImageDataKey           = "versions.yaml"
	nightlyImagePrefix        = "quay.io/dell/container-storage-modules/"
	defaultOperatorNamespace  = "dell-csm-operator"
)

// operatorNamespaceFromEnv returns the namespace the operator under test runs
// in: OPERATOR_NAMESPACE if set, otherwise dell-csm-operator.
func operatorNamespaceFromEnv() string {
	if ns := os.Getenv("OPERATOR_NAMESPACE"); ns != "" {
		return ns
	}
	return defaultOperatorNamespace
}

// CSMImageFixtures identifies runtime-generated ConfigMap fixture paths.
type CSMImageFixtures struct {
	FullPath           string
	BaselinePath       string
	SidecarsOnlyPath   string
	MissingVersionPath string
	PartialPodmonPath  string
}

type csmImageVersion struct {
	Version string            `yaml:"version" json:"version"`
	Images  map[string]string `yaml:"images" json:"images"`
}

type csmImageConfigMap struct {
	APIVersion string            `yaml:"apiVersion" json:"apiVersion"`
	Kind       string            `yaml:"kind" json:"kind"`
	Metadata   csmImageMetadata  `yaml:"metadata" json:"metadata"`
	Data       map[string]string `yaml:"data" json:"data"`
}

type csmImageMetadata struct {
	Name      string `yaml:"name" json:"name"`
	Namespace string `yaml:"namespace" json:"namespace"`
}

var nightlyImageRepositories = map[string]string{
	"powerstore":                          "csi-powerstore",
	"powerflex":                           "csi-vxflexos",
	"isilon":                              "csi-isilon",
	"powermax":                            "csi-powermax",
	"unity":                               "csi-unity",
	"cosi":                                "cosi",
	"karavi-authorization-proxy":          "csm-authorization-sidecar",
	"podmon":                              "podmon",
	"podmon-controller":                   "podmon",
	"podmon-node":                         "podmon",
	"metrics-powermax":                    "csm-metrics-powermax",
	"metrics-powerstore":                  "csm-metrics-powerstore",
	"metrics-powerflex":                   "csm-metrics-powerflex",
	"metrics-powerscale":                  "csm-metrics-powerscale",
	"dell-csi-replicator":                 "dell-csi-replicator",
	"dell-replication-controller-manager": "dell-replication-controller",
	"csipowermax-reverseproxy":            "csipowermax-reverseproxy",
	"csi-metadata-retriever":              "csi-metadata-retriever",
	"csm-authorization":                   "csm-authorization",
	"authorization-controller":            "csm-authorization-controller",
	"proxy-service":                       "csm-authorization-proxy",
	"tenant-service":                      "csm-authorization-tenant",
	"role-service":                        "csm-authorization-role",
	"storage-service":                     "csm-authorization-storage",
}

var sidecarImageKeys = map[string]struct{}{
	"attacher":                          {},
	"provisioner":                       {},
	"snapshotter":                       {},
	"registrar":                         {},
	"resizer":                           {},
	"external-health-monitor":           {},
	"csi-addons":                        {},
	"csi-metadata-retriever":            {},
	"sdc":                               {},
	"sdc-monitor":                       {},
	"cert-manager-cainjector":           {},
	"cert-manager-controller":           {},
	"cert-manager-webhook":              {},
	"objectstorage-provisioner-sidecar": {},
	"opa":                               {},
	"opa-kube-mgmt":                     {},
	"redis":                             {},
	"commander":                         {},
}

// GenerateCSMImageFixtures reads platform-specific canonical samples and writes
// all ConfigMap variants consumed by the E2E scenarios.
func GenerateCSMImageFixtures(outputDir, samplesBaseDir string, info *version.Info, openShift bool) (CSMImageFixtures, error) {
	if info == nil {
		return CSMImageFixtures{}, fmt.Errorf("CSM version information is not initialized")
	}
	if err := os.MkdirAll(outputDir, 0o700); err != nil {
		return CSMImageFixtures{}, fmt.Errorf("create E2E output directory: %w", err)
	}

	entries, err := readSelectedCSMImageSamples(samplesBaseDir, info, openShift)
	if err != nil {
		return CSMImageFixtures{}, err
	}
	if err := applyNightlyOverlay(&entries[0]); err != nil {
		return CSMImageFixtures{}, err
	}

	full := newCSMImageConfigMap(entries)
	baseline := newCSMImageConfigMap(cloneImageVersions(entries))
	sidecars := newCSMImageConfigMap(filterImageVersions(entries, sidecarImageKeys))

	missing := cloneImageVersions(entries)
	missing[0].Version = "v9.9.9"
	partial := []csmImageVersion{{Version: entries[0].Version, Images: map[string]string{}}}
	if image, ok := entries[0].Images["podmon"]; ok {
		partial[0].Images["podmon"] = image
	} else {
		return CSMImageFixtures{}, fmt.Errorf("latest CSM image mapping does not contain podmon")
	}

	fixtures := CSMImageFixtures{
		FullPath:           filepath.Join(outputDir, csmImagesFilename),
		BaselinePath:       filepath.Join(outputDir, csmImagesBaselineFilename),
		SidecarsOnlyPath:   filepath.Join(outputDir, cmSidecarsOnlyFilename),
		MissingVersionPath: filepath.Join(outputDir, csmImagesMissingFilename),
		PartialPodmonPath:  filepath.Join(outputDir, csmImagesPartialFilename),
	}
	outputs := []struct {
		path string
		data csmImageConfigMap
	}{
		{fixtures.FullPath, full},
		{fixtures.BaselinePath, baseline},
		{fixtures.SidecarsOnlyPath, sidecars},
		{fixtures.MissingVersionPath, newCSMImageConfigMap(missing)},
		{fixtures.PartialPodmonPath, newCSMImageConfigMap(partial)},
	}
	for _, output := range outputs {
		if err := writeCSMImageConfigMap(output.path, output.data); err != nil {
			if cleanupErr := CleanupCSMImageFixtures(fixtures); cleanupErr != nil {
				return CSMImageFixtures{}, fmt.Errorf("%w; cleanup failed: %v", err, cleanupErr)
			}
			return CSMImageFixtures{}, err
		}
	}
	return fixtures, nil
}

// ApplyCSMImageFixture applies a generated ConfigMap fixture to the cluster.
func ApplyCSMImageFixture(path string) error {
	cmd := exec.Command("kubectl", "apply", "-f", path) // #nosec G204 -- path is generated by the E2E fixture generator
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("apply generated fixture %s: %w: %s", path, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// CleanupCSMImageFixtures removes only the runtime-generated image fixtures.
func CleanupCSMImageFixtures(fixtures CSMImageFixtures) error {
	paths := []string{
		fixtures.FullPath,
		fixtures.BaselinePath,
		fixtures.SidecarsOnlyPath,
		fixtures.MissingVersionPath,
		fixtures.PartialPodmonPath,
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove generated fixture %s: %w", path, err)
		}
	}
	return nil
}

func readSelectedCSMImageSamples(samplesBaseDir string, info *version.Info, openShift bool) ([]csmImageVersion, error) {
	filename := "k8s.yaml"
	if openShift {
		filename = "ocp.yaml"
	}

	entries := make([]csmImageVersion, 0, 3)
	for _, index := range []int{version.Latest, version.NMinusOne, version.NMinusTwo} {
		csmVersion := info.CSMVersion(index)
		if csmVersion == "" {
			return nil, fmt.Errorf("CSM version at index %d is unavailable", index)
		}
		path := filepath.Join(samplesBaseDir, csmVersion, "configmaps", filename)
		entry, err := readCanonicalCSMImageSample(path)
		if err != nil {
			platform := "Kubernetes"
			if openShift {
				platform = "OpenShift"
			}
			return nil, fmt.Errorf("read %s image mapping for %s: %w", platform, csmVersion, err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func readCanonicalCSMImageSample(path string) (csmImageVersion, error) {
	var configMap csmImageConfigMap
	data, err := os.ReadFile(path) // #nosec G304 -- path is constructed from repository samples
	if err != nil {
		return csmImageVersion{}, fmt.Errorf("read %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, &configMap); err != nil {
		return csmImageVersion{}, fmt.Errorf("unmarshal %s: %w", path, err)
	}
	if configMap.APIVersion != "v1" || configMap.Kind != "ConfigMap" {
		return csmImageVersion{}, fmt.Errorf("%s must be a v1 ConfigMap", path)
	}
	if configMap.Metadata.Name != "csm-images" || configMap.Metadata.Namespace != defaultOperatorNamespace {
		return csmImageVersion{}, fmt.Errorf(
			"%s has unexpected ConfigMap metadata (name=%q, namespace=%q)",
			path, configMap.Metadata.Name, configMap.Metadata.Namespace)
	}
	versionsYAML := strings.TrimSpace(configMap.Data[csmImageDataKey])
	if versionsYAML == "" {
		return csmImageVersion{}, fmt.Errorf("%s is missing data.%s", path, csmImageDataKey)
	}
	var entries []csmImageVersion
	if err := yaml.Unmarshal([]byte(versionsYAML), &entries); err != nil {
		return csmImageVersion{}, fmt.Errorf("unmarshal %s.%s: %w", path, csmImageDataKey, err)
	}
	if len(entries) != 1 {
		return csmImageVersion{}, fmt.Errorf("%s must contain exactly one version entry, found %d", path, len(entries))
	}
	entry := entries[0]
	parentVersion := filepath.Base(filepath.Dir(filepath.Dir(path)))
	if entry.Version != parentVersion {
		return csmImageVersion{}, fmt.Errorf("%s version %q does not match parent directory %q", path, entry.Version, parentVersion)
	}
	if len(entry.Images) == 0 {
		return csmImageVersion{}, fmt.Errorf("%s version %q has no images", path, entry.Version)
	}
	for key, image := range entry.Images {
		if strings.TrimSpace(image) == "" {
			return csmImageVersion{}, fmt.Errorf("%s version %q has empty image value for key %q", path, entry.Version, key)
		}
	}
	return entry, nil
}

func applyNightlyOverlay(entry *csmImageVersion) error {
	for key, image := range entry.Images {
		if !isDellImage(image) || key == "sdc" || key == "sdc-monitor" {
			continue
		}
		repository, ok := nightlyImageRepositories[key]
		if !ok {
			return fmt.Errorf("no nightly image mapping for Dell product key %q", key)
		}
		entry.Images[key] = nightlyImagePrefix + repository + ":nightly"
	}
	return nil
}

func isDellImage(image string) bool {
	return strings.HasPrefix(image, "quay.io/dell/") ||
		strings.HasPrefix(image, "registry.connect.redhat.com/dell-emc/") ||
		strings.HasPrefix(image, "csm.artifactory.cec.lab.emc.com/csm-users/")
}

func cloneImageVersions(entries []csmImageVersion) []csmImageVersion {
	cloned := make([]csmImageVersion, len(entries))
	for i, entry := range entries {
		cloned[i] = csmImageVersion{Version: entry.Version, Images: make(map[string]string, len(entry.Images))}
		for key, image := range entry.Images {
			cloned[i].Images[key] = image
		}
	}
	return cloned
}

func filterImageVersions(entries []csmImageVersion, allowed map[string]struct{}) []csmImageVersion {
	filtered := cloneImageVersions(entries)
	for i := range filtered {
		for key := range filtered[i].Images {
			if _, ok := allowed[key]; !ok {
				delete(filtered[i].Images, key)
			}
		}
	}
	return filtered
}

func newCSMImageConfigMap(entries []csmImageVersion) csmImageConfigMap {
	return csmImageConfigMap{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Metadata: csmImageMetadata{
			Name:      "csm-images",
			Namespace: operatorNamespaceFromEnv(),
		},
		Data: map[string]string{csmImageDataKey: marshalImageVersions(entries)},
	}
}

const generatedConfigMapDisclaimer = "# AUTO-GENERATED FILE - DO NOT EDIT.\n# Generated by the CSM operator E2E image fixture generator.\n\n"

func marshalImageVersions(entries []csmImageVersion) string {
	data, _ := goYAML.Marshal(entries)
	return string(data)
}

func writeCSMImageConfigMap(path string, configMap csmImageConfigMap) error {
	data, err := goYAML.Marshal(configMap)
	if err != nil {
		return fmt.Errorf("marshal generated fixture %s: %w", path, err)
	}
	data = append([]byte(generatedConfigMapDisclaimer), data...)
	if err := os.WriteFile(path, data, 0o644); err != nil { // #nosec G306 -- E2E fixture files are intentionally readable by kubectl
		return fmt.Errorf("write generated fixture %s: %w", path, err)
	}
	return nil
}
