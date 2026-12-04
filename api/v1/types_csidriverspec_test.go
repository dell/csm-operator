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

package v1

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCSIDriverSpecStorageCapacityRoundTrip(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		expected *bool
		wantKey  bool
	}{
		{"explicit false is preserved", `{"storageCapacity":false}`, boolRef(false), true},
		{"explicit true is preserved", `{"storageCapacity":true}`, boolRef(true), true},
		{"omitted stays nil and is not written", `{"fSGroupPolicy":"File"}`, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var spec CSIDriverSpec
			require.NoError(t, json.Unmarshal([]byte(tt.in), &spec))
			assert.Equal(t, tt.expected, spec.StorageCapacity)

			out, err := json.Marshal(spec)
			require.NoError(t, err)
			var m map[string]interface{}
			require.NoError(t, json.Unmarshal(out, &m))
			_, ok := m["storageCapacity"]
			assert.Equal(t, tt.wantKey, ok)
		})
	}
}

func TestCSIDriverSpecDeepCopyStorageCapacity(t *testing.T) {
	spec := &CSIDriverSpec{StorageCapacity: boolRef(false)}
	cp := spec.DeepCopy()
	require.NotNil(t, cp.StorageCapacity)
	assert.False(t, *cp.StorageCapacity)

	*spec.StorageCapacity = true
	assert.False(t, *cp.StorageCapacity, "deep copy must not share the pointer")
}

func boolRef(v bool) *bool { return &v }
