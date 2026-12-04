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

package drivers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCosiControllerEventsRoleAllowsPatch(t *testing.T) {
	versions := []string{"v1.1.0", "v1.2.0", "v1.3.0"}

	for _, version := range versions {
		t.Run(version, func(t *testing.T) {
			path := filepath.Join("..", "..", "operatorconfig", "driverconfig", "cosi", version, "controller.yaml")
			manifest, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			eventsStart := strings.Index(string(manifest), "      - events")
			if eventsStart == -1 {
				t.Fatal("COSI controller ClusterRole does not grant access to events")
			}

			nextRule := strings.Index(string(manifest)[eventsStart:], "\n  - apiGroups:")
			if nextRule == -1 {
				t.Fatal("could not locate the end of the events RBAC rule")
			}

			eventsRule := string(manifest)[eventsStart : eventsStart+nextRule]
			if !strings.Contains(eventsRule, "      - patch") {
				t.Fatalf("events RBAC rule does not allow patch:\n%s", eventsRule)
			}
		})
	}
}
