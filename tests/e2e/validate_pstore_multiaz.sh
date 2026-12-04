#!/bin/bash
# Copyright © 2025 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#      http://www.apache.org/licenses/LICENSE-2.0
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# validate_pstore_multiaz.sh
# BR-88942 PowerStore Multi-AZ operator wiring scope validation.
#
# Usage: validate_pstore_multiaz.sh <namespace>
#
# Validates:
#   1. X_CSI_CAPACITY_POLL_INTERVAL is present in the controller Deployment
#      but NOT in the node DaemonSet (controller-only scope, DEP-A).
#   2. X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY is present in both the controller
#      Deployment and the node DaemonSet (DEP-B).
#   3. POD_NAME is wired via downward API (valueFrom: metadata.name) in the
#      controller Deployment, confirming GAP-001 fix for Warning events.
#   4. POD_NAME is wired via downward API in the node DaemonSet (GAP-001).

set -e

NS="${1:-}"
if [ -z "$NS" ]; then
  echo "Usage: $0 <namespace>"
  exit 1
fi

DRIVER=powerstore
CONTROLLER_DEP="${DRIVER}-controller"
NODE_DS="${DRIVER}-node"
PASS_COUNT=0
FAIL=0

pass() {
  echo "PASS: $1"
  PASS_COUNT=$((PASS_COUNT + 1))
}

fail() {
  echo "FAIL: $1"
  FAIL=1
}

# ---------------------------------------------------------------------------
# 1. X_CSI_CAPACITY_POLL_INTERVAL — controller only (DEP-A)
# ---------------------------------------------------------------------------
if kubectl get deployment "$CONTROLLER_DEP" -n "$NS" -o yaml \
    | grep -q "X_CSI_CAPACITY_POLL_INTERVAL"; then
  pass "X_CSI_CAPACITY_POLL_INTERVAL present in controller Deployment (DEP-A)"
else
  fail "X_CSI_CAPACITY_POLL_INTERVAL missing from controller Deployment (DEP-A)"
fi

if kubectl get daemonset "$NODE_DS" -n "$NS" -o yaml \
    | grep -q "X_CSI_CAPACITY_POLL_INTERVAL"; then
  fail "X_CSI_CAPACITY_POLL_INTERVAL unexpectedly present in node DaemonSet (must be controller-only, DEP-A)"
else
  pass "X_CSI_CAPACITY_POLL_INTERVAL correctly absent from node DaemonSet (DEP-A scope isolation)"
fi

# ---------------------------------------------------------------------------
# 2. X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY — both controller and node (DEP-B)
# ---------------------------------------------------------------------------
if kubectl get deployment "$CONTROLLER_DEP" -n "$NS" -o yaml \
    | grep -q "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY"; then
  pass "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY present in controller Deployment (DEP-B)"
else
  fail "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY missing from controller Deployment (DEP-B)"
fi

if kubectl get daemonset "$NODE_DS" -n "$NS" -o yaml \
    | grep -q "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY"; then
  pass "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY present in node DaemonSet (DEP-B)"
else
  fail "X_CSI_POWERSTORE_ZONE_TOPOLOGY_KEY missing from node DaemonSet (DEP-B)"
fi

# ---------------------------------------------------------------------------
# 3. POD_NAME via downward API — controller (GAP-001)
# ---------------------------------------------------------------------------
if kubectl get deployment "$CONTROLLER_DEP" -n "$NS" -o yaml \
    | grep -A5 "name: POD_NAME" | grep -q "metadata.name"; then
  pass "POD_NAME wired via downward API (metadata.name) in controller Deployment (GAP-001)"
else
  fail "POD_NAME downward API (metadata.name) missing from controller Deployment (GAP-001)"
fi

# ---------------------------------------------------------------------------
# 4. POD_NAME via downward API — node (GAP-001)
# ---------------------------------------------------------------------------
if kubectl get daemonset "$NODE_DS" -n "$NS" -o yaml \
    | grep -A5 "name: POD_NAME" | grep -q "metadata.name"; then
  pass "POD_NAME wired via downward API (metadata.name) in node DaemonSet (GAP-001)"
else
  fail "POD_NAME downward API (metadata.name) missing from node DaemonSet (GAP-001)"
fi

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
echo ""
echo "Results: $PASS_COUNT PASS, $FAIL FAIL"
if [ "$FAIL" -ne 0 ]; then
  exit 1
fi
exit 0
