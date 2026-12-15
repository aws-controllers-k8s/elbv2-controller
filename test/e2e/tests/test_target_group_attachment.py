# Copyright Amazon.com Inc. or its affiliates. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License"). You may
# not use this file except in compliance with the License. A copy of the
# License is located at
#
#     http://aws.amazon.com/apache2.0/
#
# or in the "license" file accompanying this file. This file is distributed
# on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either
# express or implied. See the License for the specific language governing
# permissions and limitations under the License.

"""Manage one ELBv2 registration alongside an external registration."""

import time
from contextlib import contextmanager

import boto3
import pytest
from acktest.k8s import condition
from acktest.k8s import resource as k8s
from acktest.resources import random_suffix_name
from kubernetes.client.rest import ApiException

from e2e import CRD_GROUP, CRD_VERSION, load_elbv2_resource, service_marker
from e2e.bootstrap_resources import get_bootstrap_resources

NAMESPACE = "default"
IGNORE_DRIFT = "services.k8s.aws/ignore-field-drift"
SYNCED = condition.CONDITION_TYPE_RESOURCE_SYNCED
EXTERNAL_PORT = 8081
POLL_SECONDS = 2
WAIT_PERIODS = 60


def delete_resource(ref):
    try:
        _, deleted = k8s.delete_custom_resource(ref, WAIT_PERIODS, POLL_SECONDS)
    except ApiException as err:
        if err.status != 404:
            raise
        return
    assert deleted, f"{ref} still exists after deletion"


@contextmanager
def synced_resource(plural, manifest):
    ref = k8s.CustomResourceReference(
        CRD_GROUP, CRD_VERSION, plural, manifest["metadata"]["name"], namespace=NAMESPACE
    )
    k8s.create_custom_resource(ref, manifest)
    try:
        assert k8s.wait_on_condition(ref, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
        yield ref
    finally:
        delete_resource(ref)


@pytest.fixture
def shared_target_group(ignore_field_drift_enabled):
    name = random_suffix_name("tg-attachment", 24)
    manifest = load_elbv2_resource("target_group_ip", {
        "TARGET_GROUP_NAME": name,
        "VPC_ID": get_bootstrap_resources().ACKVPC.vpc_id,
    })
    manifest["metadata"]["annotations"] = {IGNORE_DRIFT: "spec.targets"}
    manifest["spec"]["attributes"] = [
        {"key": "deregistration_delay.timeout_seconds", "value": "0"}
    ]
    with synced_resource("targetgroups", manifest) as ref:
        yield ref, k8s.get_resource(ref)["status"]["ackResourceMetadata"]["arn"]


@pytest.fixture
def target_interface():
    ec2 = boto3.client("ec2")
    subnet = get_bootstrap_resources().ACKVPC.public_subnets.subnet_ids[0]
    interface = ec2.create_network_interface(SubnetId=subnet)["NetworkInterface"]
    try:
        yield interface
    finally:
        ec2.delete_network_interface(NetworkInterfaceId=interface["NetworkInterfaceId"])


def attachment_manifest(group, ip):
    return load_elbv2_resource("target_group_attachment", {
        "TARGET_GROUP_NAME": group.name,
        "ATTACHMENT_NAME": random_suffix_name("attachment", 24),
        "TARGET_IP": ip,
    })


def wait_for_targets(elbv2, arn, expected):
    """Wait for the full set, including completion of any deregistrations."""
    for _ in range(WAIT_PERIODS):
        response = elbv2.describe_target_health(TargetGroupArn=arn)
        registrations = {
            (desc["Target"]["Id"], desc["Target"]["Port"]): desc["TargetHealth"]["State"]
            for desc in response["TargetHealthDescriptions"]
        }
        if (
            registrations.keys() == expected
            and len(response["TargetHealthDescriptions"]) == len(expected)
            and all(not state.endswith("draining") for state in registrations.values())
        ):
            return
        time.sleep(POLL_SECONDS)
    pytest.fail(f"expected registrations {expected}, last observed {registrations}")


@service_marker
@pytest.mark.parametrize(
    "by_reference", [True, False], ids=["ref-default-port", "arn-explicit-port-and-zone"]
)
def test_target_group_attachment(elbv2_client, shared_target_group, target_interface, by_reference):
    group, arn = shared_target_group
    ip = target_interface["PrivateIpAddress"]
    manifest = attachment_manifest(group, ip)
    if by_reference:
        port = 80  # ELB supplies the target group's default port and infers the zone.
    else:
        port = 8080
        del manifest["spec"]["targetGroupRef"]
        manifest["spec"]["targetGroupARN"] = arn
        manifest["spec"]["target"].update(
            port=port, availabilityZone=target_interface["AvailabilityZone"]
        )

    external = (ip, EXTERNAL_PORT)
    managed = (ip, port)
    elbv2_client.register_targets(TargetGroupArn=arn, Targets=[{"Id": ip, "Port": EXTERNAL_PORT}])
    wait_for_targets(elbv2_client, arn, {external})

    with synced_resource("targetgroupattachments", manifest) as attachment:
        wait_for_targets(elbv2_client, arn, {managed, external})

        before = condition.get_synced_last_transition_time(group)
        assert before is not None
        k8s.patch_custom_resource(group, {"spec": {"healthCheckPath": "/ready"}})
        assert k8s.wait_on_condition_after(group, SYNCED, "True", before, WAIT_PERIODS, POLL_SECONDS)
        groups = elbv2_client.describe_target_groups(TargetGroupArns=[arn])["TargetGroups"]
        assert groups[0]["HealthCheckPath"] == "/ready"
        assert "targets" not in k8s.get_resource(group)["spec"]
        wait_for_targets(elbv2_client, arn, {managed, external})

        elbv2_client.deregister_targets(TargetGroupArn=arn, Targets=[{"Id": ip, "Port": port}])
        wait_for_targets(elbv2_client, arn, {external})
        # This AWS write does not trigger a Kubernetes watch event. Request a reconcile.
        k8s.patch_custom_resource(attachment, {"metadata": {"annotations": {
            "e2e.test.ack.aws.dev/reconcile-probe": "restore-target"
        }}})
        wait_for_targets(elbv2_client, arn, {managed, external})
        assert k8s.wait_on_condition(attachment, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
        assert k8s.get_resource(attachment)["spec"]["target"] == manifest["spec"]["target"]

    wait_for_targets(elbv2_client, arn, {external})
    # Removing the annotation gives the parent ownership of all registrations.
    k8s.patch_custom_resource(group, {"metadata": {"annotations": {IGNORE_DRIFT: None}}})
    wait_for_targets(elbv2_client, arn, set())
    assert k8s.wait_on_condition(group, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)


@service_marker
def test_target_group_attachment_after_group_cr_deleted(
    elbv2_client, shared_target_group, target_interface
):
    group, arn = shared_target_group
    ip = target_interface["PrivateIpAddress"]
    port = 80
    managed = (ip, port)
    external = (ip, EXTERNAL_PORT)
    elbv2_client.register_targets(
        TargetGroupArn=arn,
        Targets=[{"Id": ip, "Port": port}, {"Id": ip, "Port": EXTERNAL_PORT}],
    )
    wait_for_targets(elbv2_client, arn, {managed, external})

    manifest = attachment_manifest(group, ip)
    manifest["metadata"]["annotations"] = {"services.k8s.aws/adoption-policy": "adopt-or-create"}
    manifest["spec"]["target"]["port"] = port

    try:
        k8s.patch_custom_resource(group, {"metadata": {"annotations": {
            "services.k8s.aws/deletion-policy": "retain"
        }}})
        with synced_resource("targetgroupattachments", manifest) as attachment:
            adopted = k8s.get_resource(attachment)
            assert adopted["metadata"]["annotations"]["services.k8s.aws/adopted"] == "true"
            registration = adopted["status"]["registration"]
            assert registration["targetGroupARN"] == arn
            assert registration["id"] == ip
            assert registration["port"] == port
            with pytest.raises(ApiException) as invalid:
                k8s.patch_custom_resource(attachment, {"spec": {"target": {"port": EXTERNAL_PORT}}})
            assert invalid.value.status == 422
            assert "immutable" in invalid.value.body

            delete_resource(group)
            wait_for_targets(elbv2_client, arn, {managed, external})

        wait_for_targets(elbv2_client, arn, {external})
    finally:
        # Finish Kubernetes cleanup before removing the retained AWS group, even on failure.
        delete_resource(group)
        try:
            elbv2_client.delete_target_group(TargetGroupArn=arn)
        except elbv2_client.exceptions.TargetGroupNotFoundException:
            pass
