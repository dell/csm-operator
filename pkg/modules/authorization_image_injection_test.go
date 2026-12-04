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

package modules

import (
	"context"
	"testing"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/operatorutils"
	"github.com/stretchr/testify/assert"
)

// The renderer substitutes image strings into YAML text. Even if an image string reached it
// without passing the PreChecks allowlist, it must refuse to render rather than let the string
// add keys (here a privileged securityContext) to the Deployment.
func TestGetAuthorizationServerDeployment_RefusesInjectedImage(t *testing.T) {
	payload := "quay.io/dell/x:1\n          securityContext:\n            privileged: true"
	setters := map[string]func(c *csmv1.ContainerTemplate){
		"roleService":             func(c *csmv1.ContainerTemplate) { c.RoleService = payload },
		"authorizationController": func(c *csmv1.ContainerTemplate) { c.AuthorizationController = payload },
	}
	for name, set := range setters {
		t.Run(name, func(t *testing.T) {
			cr := CsmAuthorizationCR()
			auth := cr.Spec.Modules[0]
			for i := range auth.Components {
				if auth.Components[i].Name == AuthProxyServerComponent {
					set(&auth.Components[i])
				}
			}
			out, err := getAuthorizationServerDeployment(context.TODO(), operatorConfig, cr, auth, operatorutils.VersionSpec{})
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "invalid image for YAML substitution")
			assert.NotContains(t, out, "privileged: true")
		})
	}
}

func TestGetAuthorizationServerDeployment_ValidImageStillRenders(t *testing.T) {
	const img = "quay.io/dell/container-storage-modules/csm-authorization:v2.7.0"
	cr := CsmAuthorizationCR()
	auth := cr.Spec.Modules[0]
	for i := range auth.Components {
		if auth.Components[i].Name == AuthProxyServerComponent {
			auth.Components[i].RoleService = img
		}
	}
	out, err := getAuthorizationServerDeployment(context.TODO(), operatorConfig, cr, auth, operatorutils.VersionSpec{})
	assert.NoError(t, err)
	assert.Contains(t, out, img)
}
