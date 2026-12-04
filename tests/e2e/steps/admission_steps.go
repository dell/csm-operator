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

// E2E steps for CRD admission (schema / CEL) validation of the ContainerStorageModule
// resource. Unlike the "Apply custom resource" step, which retries and fails the scenario
// when the API server rejects a CR, these steps assert that a CR IS rejected at admission
// and that the rejection carries the expected message.

import (
	"fmt"
	"strings"

	"k8s.io/kubernetes/test/e2e/framework/kubectl"
)

// checkAdmissionRejection decides whether a failed `kubectl apply` was rejected for the
// expected reason. applyErr is the error returned by the apply; output is its combined
// stdout and stderr.
func checkAdmissionRejection(applyErr error, output, expected string) error {
	if applyErr == nil {
		return fmt.Errorf("expected the CR to be rejected at admission, but it was accepted")
	}
	if !strings.Contains(output, expected) {
		return fmt.Errorf("the CR was rejected, but not with the expected message %q; output: %s", expected, output)
	}
	return nil
}

// applyCustomResourceRejected applies CR [crNum] once and asserts the API server rejects it
// with an error containing the expected message. If the CR is unexpectedly accepted it is
// deleted again, so a failed assertion does not leave a CR behind.
func (step *Step) applyCustomResourceRejected(res Resource, crNumStr, expected string) error {
	cr, crContent, err := crContentForIndex(res, crNumStr)
	if err != nil {
		return err
	}

	stdout, stderr, applyErr := kubectl.NewKubectlCommand("", "apply", "--validate=true", "-f", "-").
		WithStdinData(crContent).ExecWithFullOutput()

	if applyErr == nil {
		// Best-effort cleanup; the assertion below reports the real failure.
		_, _, _ = kubectl.NewKubectlCommand("", "delete", "--ignore-not-found", "-f", "-").
			WithStdinData(crContent).ExecWithFullOutput()
	}

	if err := checkAdmissionRejection(applyErr, stdout+stderr, expected); err != nil {
		return fmt.Errorf("CR %s/%s: %w", cr.Namespace, cr.Name, err)
	}
	return nil
}
