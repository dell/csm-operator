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
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const storageAPIVersion = "csm-authorization.storage.dell.com/v1"

func validateStorageStatusFields(storage *unstructured.Unstructured) error {
	for _, field := range []string{"unisphereVersion", "restAPIVersion"} {
		value, found, err := unstructured.NestedString(storage.Object, "status", field)
		if err != nil {
			return fmt.Errorf("failed to read status.%s: %w", field, err)
		}
		if !found || strings.TrimSpace(value) == "" {
			return fmt.Errorf("status.%s is not populated", field)
		}
	}
	return nil
}

func (step *Step) validateStorageStatusFields(_ Resource, storageType string) error {
	envName := strings.ToUpper(storageType) + "_STORAGE"
	storageName := os.Getenv(envName)
	if storageName == "" {
		return fmt.Errorf("%s is not set", envName)
	}

	namespace := os.Getenv("E2E_NS_AUTH")
	if namespace == "" {
		return fmt.Errorf("E2E_NS_AUTH is not set")
	}

	var lastErr error
	err := wait.PollUntilContextTimeout(context.Background(), 2*time.Second, 5*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			storage := &unstructured.Unstructured{}
			storage.SetAPIVersion(storageAPIVersion)
			storage.SetKind("Storage")
			if err := step.ctrlClient.Get(ctx, client.ObjectKey{
				Namespace: namespace,
				Name:      storageName,
			}, storage); err != nil {
				lastErr = fmt.Errorf("failed to get Storage %s/%s: %w", namespace, storageName, err)
				return false, nil
			}

			if err := validateStorageStatusFields(storage); err != nil {
				lastErr = err
				return false, nil
			}
			return true, nil
		})
	if err != nil {
		if lastErr != nil {
			return fmt.Errorf("Storage %s/%s status fields were not populated: %w", namespace, storageName, lastErr)
		}
		return fmt.Errorf("Storage %s/%s status fields were not populated: %w", namespace, storageName, err)
	}

	return nil
}
