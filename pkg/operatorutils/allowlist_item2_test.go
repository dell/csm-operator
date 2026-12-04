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
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
)

// The NGINX_PROXY_IMAGE env is a CR-supplied image placeholder and must be
// collected for allowlist validation.
func TestCollectUserSuppliedImages_NginxProxyEnv(t *testing.T) {
	cr := &csmv1.ContainerStorageModule{}
	cr.Spec.Modules = []csmv1.Module{{
		Name: csmv1.Observability,
		Components: []csmv1.ContainerTemplate{{
			Name: "otel-collector",
			Envs: []corev1.EnvVar{
				{Name: "NGINX_PROXY_IMAGE", Value: "attacker.example.com/evil:1"},
				{Name: "SOME_OTHER_ENV", Value: "not-an-image"},
			},
		}},
	}}

	imgs := collectUserSuppliedImages(cr)
	found := ""
	for _, v := range imgs {
		if v == "attacker.example.com/evil:1" {
			found = v
		}
		if v == "not-an-image" {
			t.Fatalf("non-image env value must not be collected: %q", v)
		}
	}
	if found == "" {
		t.Fatalf("NGINX_PROXY_IMAGE env value was not collected: %+v", imgs)
	}
}

// Prefix-spoofing references must not be accepted against a trusted prefix.
func TestIsImageAllowed_SpoofHardening(t *testing.T) {
	c := &ImageAllowlistConfig{AllowedRegistries: []string{"quay.io/dell"}}
	cases := []struct {
		image string
		want  bool
	}{
		{"quay.io/dell/csi-powerstore:v2.19.0", true},
		{"quay.io/dell/img@sha256:abc", true},
		{"quay.io/dell@evil.com/x:tag", false},
		{"quay.io/dell/../attacker/x:1", false},
		{"attacker.example.com/evil:1", false},
	}
	for _, tc := range cases {
		if got := c.IsImageAllowed(tc.image); got != tc.want {
			t.Errorf("IsImageAllowed(%q) = %v, want %v", tc.image, got, tc.want)
		}
	}
}
