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

package steps

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestValidateStorageStatusFields(t *testing.T) {
	tests := []struct {
		name    string
		status  map[string]interface{}
		wantErr string
	}{
		{
			name: "both fields populated",
			status: map[string]interface{}{
				"unisphereVersion": "10.3.0.0",
				"restAPIVersion":   "103",
			},
		},
		{
			name: "unisphere version missing",
			status: map[string]interface{}{
				"restAPIVersion": "103",
			},
			wantErr: "unisphereVersion",
		},
		{
			name: "rest api version empty",
			status: map[string]interface{}{
				"unisphereVersion": "10.3.0.0",
				"restAPIVersion":   " ",
			},
			wantErr: "restAPIVersion",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := &unstructured.Unstructured{
				Object: map[string]interface{}{
					"status": tt.status,
				},
			}

			err := validateStorageStatusFields(storage)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateStorageStatusFields() returned unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateStorageStatusFields() error = %v, want field %q", err, tt.wantErr)
			}
		})
	}
}
