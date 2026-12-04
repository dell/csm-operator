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
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	csmv1 "github.com/dell/csm-operator/api/v1"
	"github.com/dell/csm-operator/pkg/logger"
	"github.com/dell/csm-operator/pkg/version"
)

// UpgradeDecision is the outcome of evaluating an upgrade against the upgrade policy.
type UpgradeDecision struct {
	// Allowed is true when the upgrade may proceed.
	Allowed bool
	// SkipUpgrade is true when the source is older than the N-2 window but at or
	// above the skip-upgrade floor. Skip upgrades are never snapshotted or rolled back.
	SkipUpgrade bool
	// RollbackEligible is true when automatic rollback may be attempted if the
	// upgrade fails, i.e. the source is inside the N-2 window.
	RollbackEligible bool
	// Reason explains a rejection, or describes a skip upgrade.
	Reason string
}

// GetPreviouslyAppliedVersion returns spec.version from the previously applied CR
// annotation, or "" when the annotation is absent, unreadable, or has no spec.version.
func GetPreviouslyAppliedVersion(cr *csmv1.ContainerStorageModule) string {
	previous, ok := cr.GetAnnotations()[PreviouslyAppliedConfigurationKey]
	if !ok || previous == "" {
		return ""
	}
	var applied struct {
		Spec struct {
			Version string `json:"version"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(previous), &applied); err != nil {
		return ""
	}
	return applied.Spec.Version
}

// HasUpgradeInProgressMarker reports whether the annotations show an upgrade in
// progress: a pre-upgrade snapshot (rollback-eligible) or a rollback-eligibility
// marker (also set for skip upgrades, which have no snapshot).
func HasUpgradeInProgressMarker(annotations map[string]string) bool {
	if _, ok := annotations[preUpgradeSnapshotKey]; ok {
		return true
	}
	_, ok := annotations[UpgradeRollbackEligibleKey]
	return ok
}

// policyEntity maps a component type to its entity key in csm-releases.yaml.
func policyEntity[T CSMComponentType](componentType T) string {
	entity := string(componentType)
	if entity == string(csmv1.Authorization) {
		return string(csmv1.AuthorizationServer)
	}
	return entity
}

func legacyDecision[T CSMComponentType](ctx context.Context, oldConfig, newConfig string, componentType T, op OperatorConfig) (UpgradeDecision, error) {
	valid, err := IsValidUpgrade(ctx, oldConfig, newConfig, componentType, op)
	decision := UpgradeDecision{Allowed: valid, RollbackEligible: valid}
	if err != nil {
		decision.Reason = err.Error()
	}
	return decision, err
}

func belowFloorDecision(source, floor string) (UpgradeDecision, error) {
	reason := fmt.Sprintf("direct upgrade from %s is not supported; CSM %s or later is required, "+
		"manually upgrade this CR to CSM %s first and then upgrade to the latest version", source, floor, floor)
	return UpgradeDecision{Reason: reason}, errors.New(reason)
}

// EvaluateUpgrade applies the upgrade policy from csm-releases.yaml.
//
//   - Sources below the skip-upgrade floor are rejected with guidance to upgrade to the floor first.
//   - Sources inside the N-2 window are validated with IsValidUpgrade and are rollback eligible.
//   - Sources at or above the floor but outside the window are skip upgrades: allowed, never rolled back.
//
// sourceCSMVersion is spec.version of the previously applied CR; when empty the
// config versions are compared against the per-entity floor instead. Equal config
// versions, downgrades, and releases files without an upgradePolicy use IsValidUpgrade.
// A non-nil error is returned whenever the upgrade is not allowed.
func EvaluateUpgrade[T CSMComponentType](ctx context.Context, sourceCSMVersion, oldConfig, newConfig string, componentType T, op OperatorConfig) (UpgradeDecision, error) {
	log := logger.GetLogger(ctx)

	if oldConfig == newConfig {
		return UpgradeDecision{Allowed: true}, nil
	}

	releasesPath := filepath.Join(op.ConfigDirectory, "common", "csm-releases.yaml")
	info, err := version.Load(releasesPath)
	if err != nil {
		return UpgradeDecision{Reason: err.Error()}, err
	}

	floor := info.SkipUpgradeFloor()
	if floor == "" {
		return legacyDecision(ctx, oldConfig, newConfig, componentType, op)
	}
	// Downgrades keep the legacy validation. When the source config version is
	// unknown or unparsable, a known source CSM version can still be classified.
	isUpgrade, cmpErr := MinVersionCheck(oldConfig, newConfig)
	if (cmpErr == nil && !isUpgrade) || (cmpErr != nil && sourceCSMVersion == "") {
		return legacyDecision(ctx, oldConfig, newConfig, componentType, op)
	}

	entity := policyEntity(componentType)
	var inWindow bool
	if sourceCSMVersion != "" {
		atOrAbove, cmpErr := MinVersionCheck(floor, sourceCSMVersion)
		if cmpErr != nil {
			return UpgradeDecision{Reason: cmpErr.Error()}, fmt.Errorf("invalid source CSM version %q: %w", sourceCSMVersion, cmpErr)
		}
		if !atOrAbove {
			return belowFloorDecision(sourceCSMVersion, floor)
		}
		if inWindow, err = info.IsCSMVersionInWindow(sourceCSMVersion); err != nil {
			return UpgradeDecision{Reason: err.Error()}, err
		}
	} else {
		floorConfig := info.SkipUpgradeFloorConfigVersion(entity)
		if floorConfig == "" {
			return legacyDecision(ctx, oldConfig, newConfig, componentType, op)
		}
		atOrAbove, cmpErr := MinVersionCheck(floorConfig, oldConfig)
		if cmpErr != nil {
			return UpgradeDecision{Reason: cmpErr.Error()}, fmt.Errorf("invalid source config version %q: %w", oldConfig, cmpErr)
		}
		if !atOrAbove {
			return belowFloorDecision(fmt.Sprintf("%s config version %s", entity, oldConfig), floor)
		}
		inWindow = info.IsConfigVersionInWindow(entity, oldConfig)
	}

	if inWindow {
		return legacyDecision(ctx, oldConfig, newConfig, componentType, op)
	}

	source := sourceCSMVersion
	if source == "" {
		source = fmt.Sprintf("%s config version %s", entity, oldConfig)
	}
	reason := fmt.Sprintf("skip upgrade from %s is outside the supported N-2 window; automatic rollback is not available", source)
	log.Infow("Skip upgrade accepted", "source", source, "oldConfig", oldConfig, "newConfig", newConfig)
	return UpgradeDecision{Allowed: true, SkipUpgrade: true, Reason: reason}, nil
}
