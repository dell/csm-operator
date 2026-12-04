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
	"errors"
	"testing"
)

func TestCheckAdmissionRejection(t *testing.T) {
	const want = "authorization proxy-server image overrides are forbidden when spec.version is set"
	rejected := errors.New("exit status 1")

	tests := []struct {
		name     string
		applyErr error
		output   string
		wantErr  bool
	}{
		{
			name:     "rejected with the expected message",
			applyErr: rejected,
			output:   `The ContainerStorageModule "authorization" is invalid: spec: Invalid value: "object": ` + want,
			wantErr:  false,
		},
		{
			name:     "rejected for a different reason",
			applyErr: rejected,
			output:   `The ContainerStorageModule "authorization" is invalid: spec.driver.common.image: Required value`,
			wantErr:  true,
		},
		{
			name:     "accepted although a rejection was expected",
			applyErr: nil,
			output:   "containerstoragemodule.storage.dell.com/authorization created",
			wantErr:  true,
		},
		{
			name:     "accepted, and the output happens to contain the message",
			applyErr: nil,
			output:   want,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkAdmissionRejection(tt.applyErr, tt.output, want)
			if (err != nil) != tt.wantErr {
				t.Fatalf("checkAdmissionRejection() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
