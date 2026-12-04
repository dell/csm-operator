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

package operatorutils

import (
	"context"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/stretchr/testify/assert"
)

// injectionPayload is an image reference under an allowed registry whose tail adds keys to the
// manifest it is substituted into. The registry prefix is valid, so only a syntactic check stops it.
const injectionPayload = "quay.io/dell/x:1\n          securityContext:\n            privileged: true"

func injectionTestAllowlist() *ImageAllowlistConfig {
	return &ImageAllowlistConfig{AllowedRegistries: []string{"quay.io/dell", "docker.io/library/redis"}}
}

func TestIsImageAllowed_RejectsMalformedReferences(t *testing.T) {
	al := injectionTestAllowlist()
	rejected := map[string]string{
		"newline injection":            injectionPayload,
		"carriage return":              "quay.io/dell/x:1\r\nfoo: bar",
		"leading space":                " quay.io/dell/x:1",
		"trailing space":               "quay.io/dell/x:1 ",
		"embedded space":               "quay.io/dell/x:1 --privileged",
		"tab":                          "quay.io/dell/x:1\tfoo",
		"whitespace only":              "   ",
		"percent encoding":             "quay.io/dell/%2e%2e/evil/x",
		"yaml flow chars":              "quay.io/dell/x:1, {privileged: true}",
		"quote":                        "quay.io/dell/x:1\"",
		"hash comment":                 "quay.io/dell/x:1 #",
		"url scheme":                   "http://quay.io/dell/x:1",
		"https scheme":                 "https://quay.io/dell/x:1",
		"empty path segment":           "quay.io/dell//x:1",
		"yaml document separator":      "quay.io/dell/x:1---",
		"traversal":                    "quay.io/dell/../evil/x",
		"digest host spoof":            "quay.io/dell@evil.com/x",
		"null byte":                    "quay.io/dell/x\x00",
		"non-ascii lookalike":          "quay.io/dell/х:1", // Cyrillic small ha, not Latin x
		"unlisted registry, valid ref": "evil.io/x:1",
	}
	for name, img := range rejected {
		t.Run("reject/"+name, func(t *testing.T) { assert.False(t, al.IsImageAllowed(img), "%q", img) })
	}
	accepted := []string{
		"", "quay.io/dell/csi-powerstore:v2.18.0", "quay.io/dell/x@sha256:0123456789abcdef", "QUAY.IO/DELL/x:1",
		"docker.io/library/redis:8.4.0-alpine", "redis:8", "quay.io/dell/x:v1.0.0+build.1",
	}
	for _, img := range accepted {
		t.Run("accept/"+img, func(t *testing.T) { assert.True(t, al.IsImageAllowed(img), "%q", img) })
	}
}

func TestIsRegistryAllowed_RejectsMalformedRegistries(t *testing.T) {
	al := injectionTestAllowlist()
	for _, r := range []string{"quay.io/dell/\nfoo: bar", "quay.io/dell/ x", "quay.io/dell//x", "quay.io/dell/\"x", "http://quay.io/dell/\n"} {
		assert.False(t, al.IsRegistryAllowed(r), "%q", r)
	}
	for _, r := range []string{"quay.io/dell", "https://quay.io/dell/", "quay.io/dell/sub"} {
		assert.True(t, al.IsRegistryAllowed(r), "%q", r)
	}
}

func TestValidateImageOverrides_RejectsInjectedAuthorizationImages(t *testing.T) {
	setters := map[string]func(c *csmv1.ContainerTemplate){
		"proxyService":            func(c *csmv1.ContainerTemplate) { c.ProxyService = injectionPayload },
		"tenantService":           func(c *csmv1.ContainerTemplate) { c.TenantService = injectionPayload },
		"roleService":             func(c *csmv1.ContainerTemplate) { c.RoleService = injectionPayload },
		"storageService":          func(c *csmv1.ContainerTemplate) { c.StorageService = injectionPayload },
		"authorizationController": func(c *csmv1.ContainerTemplate) { c.AuthorizationController = injectionPayload },
		"redis":                   func(c *csmv1.ContainerTemplate) { c.Redis = injectionPayload },
		"commander":               func(c *csmv1.ContainerTemplate) { c.Commander = injectionPayload },
		"opa":                     func(c *csmv1.ContainerTemplate) { c.Opa = injectionPayload },
		"opaKubeMgmt":             func(c *csmv1.ContainerTemplate) { c.OpaKubeMgmt = injectionPayload },
	}
	for field, set := range setters {
		t.Run(field, func(t *testing.T) {
			comp := csmv1.ContainerTemplate{Name: "proxy-server"}
			set(&comp)
			cr := &csmv1.ContainerStorageModule{Spec: csmv1.ContainerStorageModuleSpec{
				Modules: []csmv1.Module{{Name: csmv1.AuthorizationServer, Components: []csmv1.ContainerTemplate{comp}}},
			}}
			err := ValidateImageOverrides(context.Background(), cr, injectionTestAllowlist())
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "not a valid image reference")
		})
	}
}

func TestValidateImageOverrides_RejectsInjectedDriverImages(t *testing.T) {
	cr := &csmv1.ContainerStorageModule{Spec: csmv1.ContainerStorageModuleSpec{
		Driver: csmv1.Driver{
			Common:   &csmv1.ContainerTemplate{Image: csmv1.ImageType(injectionPayload)},
			SideCars: []csmv1.ContainerTemplate{{Name: "provisioner", Image: csmv1.ImageType(injectionPayload)}},
		},
	}}
	err := ValidateImageOverrides(context.Background(), cr, injectionTestAllowlist())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "spec.driver.common.image")
	assert.Contains(t, err.Error(), "spec.driver.sideCars[0].image")
}

func TestValidateImageString_RejectsSchemeAndEmptySegment(t *testing.T) {
	assert.Error(t, ValidateImageString("http://quay.io/dell/x", "f"))
	assert.Error(t, ValidateImageString("quay.io//x", "f"))
	assert.NoError(t, ValidateImageString("quay.io/dell/x:1@sha256:ab", "f"))
}
