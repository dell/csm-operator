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

import "testing"

func TestGetEnvWithFallback(t *testing.T) {
	t.Setenv("POWERSCALE_ENDPOINT", "10.0.0.1")

	t.Setenv("POWERSCALE_ZONE_ENDPOINT", "")
	if got := getEnvWithFallback("POWERSCALE_ZONE_ENDPOINT"); got != "10.0.0.1" {
		t.Errorf("unset zone endpoint: got %q, want the POWERSCALE_ENDPOINT value", got)
	}

	t.Setenv("POWERSCALE_ZONE_ENDPOINT", "10.0.0.2")
	if got := getEnvWithFallback("POWERSCALE_ZONE_ENDPOINT"); got != "10.0.0.2" {
		t.Errorf("set zone endpoint: got %q, want 10.0.0.2", got)
	}

	t.Setenv("POWERSCALE_ZONE_USER", "")
	if got := getEnvWithFallback("POWERSCALE_ZONE_USER"); got != "" {
		t.Errorf("variable without a fallback: got %q, want empty", got)
	}
}
