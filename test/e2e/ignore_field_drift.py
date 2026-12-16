# Copyright Amazon.com Inc. or its affiliates. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License"). You may
# not use this file except in compliance with the License. A copy of the
# License is located at
#
# 	 http://aws.amazon.com/apache2.0/
#
# or in the "license" file accompanying this file. This file is distributed
# on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either
# express or implied. See the License for the specific language governing
# permissions and limitations under the License.

"""Shared feature gate setup for tests using the ignore-field-drift annotation."""

import time

import pytest
from acktest.k8s import resource as k8s

# Controller deployment coordinates in the kind test cluster (see
# test-infra/scripts/controller-setup.sh and the controller Helm chart, which
# wires FEATURE_GATES into the --feature-gates flag).
CONTROLLER_NAMESPACE = "ack-system"
CONTROLLER_DEPLOYMENT = "ack-elbv2-controller"
CONTROLLER_CONTAINER = "controller"
FEATURE_GATE = "IgnoreFieldDrift"
# Generous window for the new pod to roll out and take over reconciliation.
ROLLOUT_WAIT_SECONDS = 120


def _apps_client():
    # Build the AppsV1Api against acktest's configured ApiClient (which points
    # at the kind cluster). A bare AppsV1Api() would default to localhost:80.
    from kubernetes import client as k8s_client
    return k8s_client.AppsV1Api(k8s._get_k8s_api_client())


def _get_feature_gates_env() -> str:
    """Returns the current value of the FEATURE_GATES env var on the controller
    container, or "" if it is unset."""
    dep = _apps_client().read_namespaced_deployment(
        CONTROLLER_DEPLOYMENT, CONTROLLER_NAMESPACE,
    )
    for c in dep.spec.template.spec.containers:
        if c.name != CONTROLLER_CONTAINER:
            continue
        for e in (c.env or []):
            if e.name == "FEATURE_GATES":
                return e.value or ""
    return ""


def _set_feature_gates_env(value: str):
    """Patches the FEATURE_GATES env var on the controller container and waits
    for the rollout to complete. The controller wires this env var into its
    --feature-gates flag (see the controller Helm chart)."""
    body = {
        "spec": {
            "template": {
                "spec": {
                    "containers": [
                        {"name": CONTROLLER_CONTAINER,
                         "env": [{"name": "FEATURE_GATES", "value": value}]},
                    ]
                }
            }
        }
    }
    _apps_client().patch_namespaced_deployment(
        CONTROLLER_DEPLOYMENT, CONTROLLER_NAMESPACE, body,
    )
    _wait_for_rollout()


def _gate_enabled_in_spec() -> bool:
    """Returns True if the controller Deployment's FEATURE_GATES env var already
    has FEATURE_GATE turned on. Read from the Deployment spec (not the running
    pod), so it reflects a patch that has been accepted but is still rolling."""
    pairs = _parse_gates(_get_feature_gates_env())
    return pairs.get(FEATURE_GATE) == "true"


def _parse_gates(existing: str) -> dict:
    """Parses a FEATURE_GATES string ("A=true,B=false") into a dict."""
    pairs = {}
    for part in filter(None, (p.strip() for p in existing.split(","))):
        if "=" in part:
            k, v = part.split("=", 1)
            pairs[k.strip()] = v.strip()
    return pairs


def _merge_gate(existing: str, gate: str, enabled: bool) -> str:
    """Returns a FEATURE_GATES string with `gate` set to `enabled`, preserving
    any other gates already present."""
    pairs = _parse_gates(existing)
    pairs[gate] = "true" if enabled else "false"
    return ",".join(f"{k}={v}" for k, v in pairs.items())


def _wait_for_rollout():
    """Blocks until the controller deployment reports all replicas updated and
    available for the current generation."""
    client = _apps_client()
    deadline = time.time() + ROLLOUT_WAIT_SECONDS
    while time.time() < deadline:
        dep = client.read_namespaced_deployment(
            CONTROLLER_DEPLOYMENT, CONTROLLER_NAMESPACE,
        )
        spec_replicas = dep.spec.replicas or 1
        status = dep.status
        if (status.observed_generation is not None
                and status.observed_generation >= dep.metadata.generation
                and (status.updated_replicas or 0) >= spec_replicas
                and (status.available_replicas or 0) >= spec_replicas
                and (status.unavailable_replicas or 0) == 0):
            # Give the fresh pod a moment to acquire leadership / start reconciling.
            time.sleep(5)
            return
        time.sleep(3)
    raise AssertionError(
        f"controller deployment {CONTROLLER_DEPLOYMENT} did not roll out within "
        f"{ROLLOUT_WAIT_SECONDS}s after toggling the {FEATURE_GATE} feature gate"
    )


@pytest.fixture(scope="session")
def ignore_field_drift_enabled():
    """Turns the IgnoreFieldDrift feature gate on for the run, exactly once, and
    deliberately never turns it back off.

    Session scope is per WORKER, not per run: pytest-xdist distributes individual
    tests across 16 worker processes with LoadScheduling, so a fixture at any
    scope is instantiated once in every worker that happens to pick up a test
    that uses this fixture. An enable/restore pair therefore rolls the shared
    controller Deployment twice for every such worker, and each restart could
    time out an unrelated listener / load balancer / target group test waiting
    on ACK.ResourceSynced.

    Two properties keep this to a single restart:

      - Check-then-set. A worker that finds the gate already on in the
        Deployment spec skips the patch. Concurrent workers that both observe it
        off compute the same FEATURE_GATES string from the same starting value,
        so the second patch leaves the pod template byte-identical, does not bump
        the Deployment generation, and does not trigger a second rollout. That
        makes an explicit cross-process lock unnecessary.

      - No restore. Restoring would cost a second rollout, and a teardown in one
        worker would disable the gate underneath a drift test still running in
        another. Leaving it on is safe because the gate is inert unless a
        resource carries the ignore-field-drift annotation. The kind cluster is
        torn down at the end of the run, so nothing outlives it.

    One rollout mid-run is still a shared-cluster hiccup. Removing it entirely
    means enabling the gate at controller setup time (FEATURE_GATES in
    test-infra's controller-setup.sh, as IAMRoleSelector already does), after
    which this fixture becomes a no-op check.
    """
    if not _gate_enabled_in_spec():
        _set_feature_gates_env(_merge_gate(_get_feature_gates_env(), FEATURE_GATE, True))
    # Whether we patched or another worker did, do not hand out the fixture
    # until the controller serving the gate is actually up.
    _wait_for_rollout()
    yield
