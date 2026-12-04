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
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/version"
)

func TestResolveExpectedModuleImageRetainsRegistryPath(t *testing.T) {
	version.ResetForTest()
	if err := version.Init("../../../operatorconfig/common/csm-releases.yaml"); err != nil {
		t.Fatalf("initialize release versions: %v", err)
	}

	cr := csmv1.ContainerStorageModule{}
	cr.Spec.Version = version.GetInfo().CSMVersion(version.Latest)
	cr.Spec.Driver.CSIDriverType = "powerstore"
	cr.Spec.CustomRegistry = "registry.example.com"
	cr.Spec.RetainImageRegistryPath = true

	got, err := resolveExpectedModuleImage(cr, "resiliency", "podmon")
	if err != nil {
		t.Fatalf("resolveExpectedModuleImage() error = %v", err)
	}
	moduleVersion := version.GetInfo().ModuleVersionAtIndex("powerstore", "resiliency", version.Latest)
	want := fmt.Sprintf("registry.example.com/dell/container-storage-modules/podmon:%s", moduleVersion)
	if got != want {
		t.Fatalf("resolveExpectedModuleImage() = %q, want %q", got, want)
	}
}

func TestResolveExpectedModuleImageUsesReleaseModuleVersion(t *testing.T) {
	version.ResetForTest()
	if err := version.Init("../../../operatorconfig/common/csm-releases.yaml"); err != nil {
		t.Fatalf("initialize release versions: %v", err)
	}

	cr := csmv1.ContainerStorageModule{}
	cr.Spec.Version = version.GetInfo().CSMVersion(version.Latest)
	cr.Spec.Driver.CSIDriverType = "powerstore"
	cr.Spec.CustomRegistry = "quay.io/dell/container-storage-modules"

	got, err := resolveExpectedModuleImage(cr, "resiliency", "podmon")
	if err != nil {
		t.Fatalf("resolveExpectedModuleImage() error = %v", err)
	}
	moduleVersion := version.GetInfo().ModuleVersionAtIndex("powerstore", "resiliency", version.Latest)
	want := fmt.Sprintf("quay.io/dell/container-storage-modules/podmon:%s", moduleVersion)
	if got != want {
		t.Fatalf("resolveExpectedModuleImage() = %q, want %q", got, want)
	}
}
