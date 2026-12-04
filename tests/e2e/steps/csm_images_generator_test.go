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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/dell/csm-operator/pkg/version"
	"sigs.k8s.io/yaml"
)

func TestGenerateCSMImageFixturesReadsCanonicalSingleVersionSamples(t *testing.T) {
	samplesDir := t.TempDir()
	outputDir := t.TempDir()
	releasesPath := filepath.Join(t.TempDir(), "csm-releases.yaml")

	if err := os.WriteFile(releasesPath, []byte("v1.3.0: {}\nv1.2.0: {}\nv1.1.0: {}\n"), 0o600); err != nil {
		t.Fatalf("write releases file: %v", err)
	}
	info, err := version.Load(releasesPath)
	if err != nil {
		t.Fatalf("load releases file: %v", err)
	}

	for _, csmVersion := range info.CSMVersions {
		path := filepath.Join(samplesDir, csmVersion, "configmaps", "k8s.yaml")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("create sample directory: %v", err)
		}
		sample := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: csm-images\n  namespace: dell-csm-operator\ndata:\n  versions.yaml: |-\n    - version: " + csmVersion + "\n      images:\n        powerstore: quay.io/dell/container-storage-modules/csi-powerstore:" + csmVersion + "\n        podmon: quay.io/dell/container-storage-modules/podmon:v1.0.0\n")
		if err := os.WriteFile(path, sample, 0o600); err != nil {
			t.Fatalf("write sample %s: %v", csmVersion, err)
		}
	}

	fixtures, err := GenerateCSMImageFixtures(outputDir, samplesDir, info, false)
	if err != nil {
		t.Fatalf("GenerateCSMImageFixtures() error = %v", err)
	}

	data, err := os.ReadFile(fixtures.FullPath)
	if err != nil {
		t.Fatalf("read generated full fixture: %v", err)
	}
	var generated struct {
		Data map[string]string `yaml:"data"`
	}
	if err := yaml.Unmarshal(data, &generated); err != nil {
		t.Fatalf("unmarshal generated fixture: %v", err)
	}
	if got := generated.Data["versions.yaml"]; got == "" {
		t.Fatal("generated fixture is missing data.versions.yaml")
	}
	var operatorVersions []operatorutils.VersionSpec
	if err := yaml.Unmarshal([]byte(generated.Data["versions.yaml"]), &operatorVersions); err != nil {
		t.Fatalf("generated versions.yaml does not match operator schema: %v", err)
	}
	if len(operatorVersions) != len(info.CSMVersions) || operatorVersions[0].Images["powerstore"] == "" {
		t.Fatalf("generated versions.yaml has unexpected operator image mappings: %#v", operatorVersions)
	}
	for _, csmVersion := range info.CSMVersions {
		if !strings.Contains(generated.Data["versions.yaml"], "version: "+csmVersion) {
			t.Errorf("generated fixture does not contain selected version %s", csmVersion)
		}
	}
}

func TestGenerateCSMImageFixturesValidatesOperatorNamespace(t *testing.T) {
	tests := []struct {
		name      string
		namespace string
		wantErr   bool
	}{
		{name: "default namespace", namespace: defaultOperatorNamespace},
		{name: "unexpected namespace", namespace: "foo", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			samplesDir, info := createGeneratorSamples(t, false)
			for _, csmVersion := range info.CSMVersions {
				path := filepath.Join(samplesDir, csmVersion, "configmaps", "k8s.yaml")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read sample %s: %v", csmVersion, err)
				}
				data = []byte(strings.Replace(
					string(data),
					"namespace: "+defaultOperatorNamespace,
					"namespace: "+tt.namespace,
					1))
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatalf("write sample %s: %v", csmVersion, err)
				}
			}

			_, err := GenerateCSMImageFixtures(t.TempDir(), samplesDir, info, false)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), `namespace="foo"`) {
					t.Fatalf("GenerateCSMImageFixtures() error = %v, want namespace in error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GenerateCSMImageFixtures() error = %v", err)
			}
		})
	}
}

func TestGenerateCSMImageFixturesUsesOperatorNamespace(t *testing.T) {
	t.Setenv("OPERATOR_NAMESPACE", "custom-operator")
	samplesDir, info := createGeneratorSamples(t, false)

	fixtures, err := GenerateCSMImageFixtures(t.TempDir(), samplesDir, info, false)
	if err != nil {
		t.Fatalf("GenerateCSMImageFixtures() error = %v", err)
	}

	configMap := readGeneratedImageConfigMap(t, fixtures.BaselinePath)
	if configMap.Metadata.Namespace != "custom-operator" {
		t.Fatalf("generated ConfigMap namespace = %q, want %q", configMap.Metadata.Namespace, "custom-operator")
	}
}

func TestGeneratedCSMImageConfigMapHasDisclaimerAndVersionBeforeImages(t *testing.T) {
	samplesDir, info := createGeneratorSamples(t, false)
	fixtures, err := GenerateCSMImageFixtures(t.TempDir(), samplesDir, info, false)
	if err != nil {
		t.Fatalf("GenerateCSMImageFixtures() error = %v", err)
	}

	raw, err := os.ReadFile(fixtures.BaselinePath)
	if err != nil {
		t.Fatalf("read generated baseline fixture: %v", err)
	}
	content := string(raw)
	const disclaimer = "# AUTO-GENERATED FILE - DO NOT EDIT."
	if !strings.HasPrefix(content, disclaimer) {
		t.Fatalf("generated ConfigMap does not start with disclaimer %q: %q", disclaimer, content[:min(len(content), 80)])
	}
	for _, field := range []string{"apiVersion: v1", "kind: ConfigMap", "metadata:", "data:"} {
		if !strings.Contains(content, field) {
			t.Fatalf("generated ConfigMap is missing top-level field %q", field)
		}
	}
	lastTopLevelField := -1
	for _, field := range []string{"apiVersion: v1", "kind: ConfigMap", "metadata:", "data:"} {
		fieldIndex := strings.Index(content, field)
		if fieldIndex < lastTopLevelField {
			t.Fatalf("generated ConfigMap top-level field %q is out of order", field)
		}
		lastTopLevelField = fieldIndex
	}
	versionIndex := strings.Index(content, "version: "+info.CSMVersion(version.Latest))
	imagesIndex := strings.Index(content, "images:")
	if versionIndex == -1 || imagesIndex == -1 || versionIndex > imagesIndex {
		t.Fatalf("generated ConfigMap places version after images: version index=%d, images index=%d", versionIndex, imagesIndex)
	}
}

func TestGenerateCSMImageFixturesFromRepositorySamples(t *testing.T) {
	version.ResetForTest()
	info, err := version.Load("../../../operatorconfig/common/csm-releases.yaml")
	if err != nil {
		t.Fatalf("load repository release metadata: %v", err)
	}
	for _, openShift := range []bool{false, true} {
		fixtures, err := GenerateCSMImageFixtures(t.TempDir(), "../../../samples", info, openShift)
		if err != nil {
			t.Fatalf("GenerateCSMImageFixtures(openShift=%t) error = %v", openShift, err)
		}
		if err := CleanupCSMImageFixtures(fixtures); err != nil {
			t.Fatalf("CleanupCSMImageFixtures(openShift=%t) error = %v", openShift, err)
		}
	}
}

func TestRepositoryCanonicalOCPMappingsContainOneEntry(t *testing.T) {
	version.ResetForTest()
	info, err := version.Load("../../../operatorconfig/common/csm-releases.yaml")
	if err != nil {
		t.Fatalf("load repository release metadata: %v", err)
	}

	for _, index := range []int{version.Latest, version.NMinusOne, version.NMinusTwo} {
		csmVersion := info.CSMVersion(index)
		path := filepath.Join("../../../samples", csmVersion, "configmaps", "ocp.yaml")
		entry, err := readCanonicalCSMImageSample(path)
		if err != nil {
			t.Fatalf("read canonical OCP mapping for %s: %v", csmVersion, err)
		}
		if entry.Version != csmVersion {
			t.Fatalf("canonical OCP mapping version = %q, want %q", entry.Version, csmVersion)
		}
	}
}

func TestReadCanonicalCSMImageSampleRejectsVersionMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.2.0", "configmaps", "k8s.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create sample directory: %v", err)
	}
	writeCanonicalSample(t, path, "v1.3.0", map[string]string{"podmon": "quay.io/dell/container-storage-modules/podmon:v1.0.0"})

	_, err := readCanonicalCSMImageSample(path)
	if err == nil || !strings.Contains(err.Error(), "does not match parent directory") {
		t.Fatalf("readCanonicalCSMImageSample() error = %v, want parent-directory mismatch", err)
	}
}

func TestGenerateCSMImageFixturesRequiresOpenShiftSamples(t *testing.T) {
	samplesDir, info := createGeneratorSamples(t, false)
	_, err := GenerateCSMImageFixtures(t.TempDir(), samplesDir, info, true)
	if err == nil || !strings.Contains(err.Error(), "ocp.yaml") {
		t.Fatalf("GenerateCSMImageFixtures() error = %v, want missing OCP mapping", err)
	}
}

func TestApplyNightlyOverlayPreservesNonProductAndSDCImages(t *testing.T) {
	entry := csmImageVersion{Version: "v1.18.0", Images: map[string]string{
		"powerstore":     "quay.io/dell/container-storage-modules/csi-powerstore:v2.18.0",
		"otel-collector": "ghcr.io/open-telemetry/opentelemetry-collector:0.160.0",
		"sdc":            "quay.io/dell/storage/powerflex/sdc:5.2-2",
	}}
	if err := applyNightlyOverlay(&entry); err != nil {
		t.Fatalf("applyNightlyOverlay() error = %v", err)
	}
	if got, want := entry.Images["powerstore"], nightlyImagePrefix+"csi-powerstore:nightly"; got != want {
		t.Errorf("powerstore image = %q, want %q", got, want)
	}
	if got, want := entry.Images["otel-collector"], "ghcr.io/open-telemetry/opentelemetry-collector:0.160.0"; got != want {
		t.Errorf("otel image = %q, want %q", got, want)
	}
	if got, want := entry.Images["sdc"], "quay.io/dell/storage/powerflex/sdc:5.2-2"; got != want {
		t.Errorf("sdc image = %q, want %q", got, want)
	}
}

func TestApplyNightlyOverlayMapsConsolidatedAuthorizationImage(t *testing.T) {
	entry := csmImageVersion{Version: "v1.19.0", Images: map[string]string{
		"csm-authorization": "quay.io/dell/container-storage-modules/csm-authorization:v2.7.0",
	}}
	if err := applyNightlyOverlay(&entry); err != nil {
		t.Fatalf("applyNightlyOverlay() error = %v", err)
	}
	if got, want := entry.Images["csm-authorization"], nightlyImagePrefix+"csm-authorization:nightly"; got != want {
		t.Errorf("csm-authorization image = %q, want %q", got, want)
	}
}

func TestApplyNightlyOverlayRejectsUnmappedDellProduct(t *testing.T) {
	entry := csmImageVersion{Version: "v1.18.0", Images: map[string]string{
		"new-product": "quay.io/dell/container-storage-modules/new-product:v1.0.0",
	}}
	if err := applyNightlyOverlay(&entry); err == nil || !strings.Contains(err.Error(), "new-product") {
		t.Fatalf("applyNightlyOverlay() error = %v, want unmapped product failure", err)
	}
}

func TestGenerateCSMImageFixturesCreatesVariantsAndCleansThemUp(t *testing.T) {
	samplesDir, info := createGeneratorSamples(t, false)
	outputDir := t.TempDir()
	fixtures, err := GenerateCSMImageFixtures(outputDir, samplesDir, info, false)
	if err != nil {
		t.Fatalf("GenerateCSMImageFixtures() error = %v", err)
	}

	full := readGeneratedImageConfigMap(t, fixtures.FullPath)
	baseline := readGeneratedImageConfigMap(t, fixtures.BaselinePath)
	sidecars := readGeneratedImageConfigMap(t, fixtures.SidecarsOnlyPath)
	missing := readGeneratedImageConfigMap(t, fixtures.MissingVersionPath)
	partial := readGeneratedImageConfigMap(t, fixtures.PartialPodmonPath)

	if got, want := baseline.Data["versions.yaml"], full.Data["versions.yaml"]; got != want {
		t.Fatal("baseline fixture differs from the generated full fixture")
	}
	if strings.Contains(sidecars.Data["versions.yaml"], "powerstore:") {
		t.Fatal("sidecars-only fixture contains a product image")
	}
	if !strings.Contains(sidecars.Data["versions.yaml"], "attacher:") {
		t.Fatal("sidecars-only fixture is missing the attacher image")
	}
	if !strings.Contains(sidecars.Data["versions.yaml"], "csi-addons:") {
		t.Fatal("sidecars-only fixture is missing the csi-addons image")
	}
	if !strings.Contains(missing.Data["versions.yaml"], "version: v9.9.9") {
		t.Fatal("missing-version fixture does not contain the unsupported version")
	}
	if !strings.Contains(partial.Data["versions.yaml"], "podmon:") || strings.Contains(partial.Data["versions.yaml"], "powerstore:") {
		t.Fatal("partial-podmon fixture is not sparse")
	}

	if err := CleanupCSMImageFixtures(fixtures); err != nil {
		t.Fatalf("CleanupCSMImageFixtures() error = %v", err)
	}
	for _, path := range []string{fixtures.FullPath, fixtures.BaselinePath, fixtures.SidecarsOnlyPath, fixtures.MissingVersionPath, fixtures.PartialPodmonPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("generated fixture %s still exists", path)
		}
	}
}

func createGeneratorSamples(t *testing.T, includeOCP bool) (string, *version.Info) {
	t.Helper()
	samplesDir := t.TempDir()
	releasesPath := filepath.Join(t.TempDir(), "csm-releases.yaml")
	if err := os.WriteFile(releasesPath, []byte("v1.3.0: {}\nv1.2.0: {}\nv1.1.0: {}\n"), 0o600); err != nil {
		t.Fatalf("write releases file: %v", err)
	}
	info, err := version.Load(releasesPath)
	if err != nil {
		t.Fatalf("load releases file: %v", err)
	}
	for _, csmVersion := range info.CSMVersions {
		writeCanonicalSample(t, filepath.Join(samplesDir, csmVersion, "configmaps", "k8s.yaml"), csmVersion, map[string]string{
			"powerstore": "quay.io/dell/container-storage-modules/csi-powerstore:" + csmVersion,
			"podmon":     "quay.io/dell/container-storage-modules/podmon:v1.0.0",
			"attacher":   "registry.k8s.io/sig-storage/csi-attacher:v1.0.0",
			"csi-addons": "quay.io/csiaddons/k8s-sidecar:v1.0.0",
		})
		if includeOCP {
			writeCanonicalSample(t, filepath.Join(samplesDir, csmVersion, "configmaps", "ocp.yaml"), csmVersion, map[string]string{
				"powerstore": "registry.connect.redhat.com/dell-emc/dell-csm-powerstore@sha256:PLACEHOLDER",
				"podmon":     "registry.connect.redhat.com/dell-emc/dell-csm-podmon@sha256:PLACEHOLDER",
				"attacher":   "registry.k8s.io/sig-storage/csi-attacher@sha256:PLACEHOLDER",
				"csi-addons": "quay.io/csiaddons/k8s-sidecar@sha256:PLACEHOLDER",
			})
		}
	}
	return samplesDir, info
}

func writeCanonicalSample(t *testing.T, path, version string, images map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create sample directory: %v", err)
	}
	imageYAML, err := yaml.Marshal(map[string]any{"images": images})
	if err != nil {
		t.Fatalf("marshal images: %v", err)
	}
	sample := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: csm-images\n  namespace: dell-csm-operator\ndata:\n  versions.yaml: |-\n    - version: " + version + "\n" + indentYAML(string(imageYAML), 6)
	if err := os.WriteFile(path, []byte(sample), 0o600); err != nil {
		t.Fatalf("write sample %s: %v", path, err)
	}
}

func indentYAML(value string, spaces int) string {
	prefix := strings.Repeat(" ", spaces)
	lines := strings.Split(strings.TrimRight(value, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n") + "\n"
}

func readGeneratedImageConfigMap(t *testing.T, path string) csmImageConfigMap {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated ConfigMap %s: %v", path, err)
	}
	var configMap csmImageConfigMap
	if err := yaml.Unmarshal(data, &configMap); err != nil {
		t.Fatalf("unmarshal generated ConfigMap %s: %v", path, err)
	}
	return configMap
}
