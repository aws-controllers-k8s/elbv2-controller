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

import json
import logging
import time
from contextlib import ExitStack, contextmanager

import boto3
import pytest
from acktest.k8s import condition
from acktest.k8s import resource as k8s
from acktest.resources import random_suffix_name
from kubernetes import client as k8s_client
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
    api = k8s_client.CustomObjectsApi(k8s._get_k8s_api_client())
    try:
        api.delete_namespaced_custom_object(ref.group, ref.version, ref.namespace, ref.plural, ref.name)
        for _ in range(WAIT_PERIODS):
            k8s.get_resource(ref)
            time.sleep(POLL_SECONDS)
    except ApiException as err:
        if err.status != 404:
            raise
        return
    pytest.fail(f"{ref} still exists after deletion")


@contextmanager
def created_resource(plural, manifest):
    ref = k8s.CustomResourceReference(
        CRD_GROUP, CRD_VERSION, plural, manifest["metadata"]["name"], namespace=NAMESPACE
    )
    k8s.create_custom_resource(ref, manifest)
    try:
        yield ref
    finally:
        delete_resource(ref)


@contextmanager
def synced_resource(plural, manifest):
    with created_resource(plural, manifest) as ref:
        assert k8s.wait_on_condition(ref, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
        yield ref


def group_manifest(name):
    manifest = load_elbv2_resource("target_group_ip", {
        "TARGET_GROUP_NAME": name,
        "VPC_ID": get_bootstrap_resources().ACKVPC.vpc_id,
    })
    manifest["spec"]["attributes"] = [
        {"key": "deregistration_delay.timeout_seconds", "value": "0"}
    ]
    return manifest


@pytest.fixture
def shared_target_group(ignore_field_drift_enabled):
    manifest = group_manifest(random_suffix_name("tg-attachment", 24))
    manifest["metadata"]["annotations"] = {IGNORE_DRIFT: "spec.targets"}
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


@contextmanager
def running_target_instance(group_name):
    ec2 = boto3.client("ec2")
    image = boto3.client("ssm").get_parameter(
        Name="/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64"
    )["Parameter"]["Value"]
    subnet = get_bootstrap_resources().ACKVPC.public_subnets.subnet_ids[0]
    instance_id = ec2.run_instances(
        ImageId=image, InstanceType="t3.nano", MinCount=1, MaxCount=1,
        NetworkInterfaces=[{
            "DeviceIndex": 0, "SubnetId": subnet, "AssociatePublicIpAddress": False,
            "DeleteOnTermination": True,
        }],
        MetadataOptions={"HttpTokens": "required"},
        TagSpecifications=[{
            "ResourceType": "instance",
            "Tags": [
                {"Key": "Name", "Value": group_name},
                {"Key": "ack-e2e-test", "Value": "elbv2-target-group-attachment"},
            ],
        }],
    )["Instances"][0]["InstanceId"]
    wait_config = {"Delay": 5, "MaxAttempts": 72}
    try:
        ec2.get_waiter("instance_running").wait(InstanceIds=[instance_id], WaiterConfig=wait_config)
        yield instance_id
    finally:
        ec2.terminate_instances(InstanceIds=[instance_id])
        ec2.get_waiter("instance_terminated").wait(InstanceIds=[instance_id], WaiterConfig=wait_config)


def attachment_manifest(group_name, ip):
    return load_elbv2_resource("target_group_attachment", {
        "TARGET_GROUP_NAME": group_name,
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
    manifest = attachment_manifest(group.name, ip)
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

    manifest = attachment_manifest(group.name, ip)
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
            assert registration["attachmentUID"] == adopted["metadata"]["uid"]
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


@service_marker
def test_attachment_waits_for_shared_target_group(
    elbv2_client, target_interface, ignore_field_drift_enabled
):
    name = random_suffix_name("tg-ownership", 24)
    ip = target_interface["PrivateIpAddress"]
    with synced_resource("targetgroups", group_manifest(name)) as group:
        arn = k8s.get_resource(group)["status"]["ackResourceMetadata"]["arn"]
        with created_resource("targetgroupattachments", attachment_manifest(name, ip)) as ref:
            resolved = condition.CONDITION_TYPE_REFERENCES_RESOLVED
            assert k8s.wait_on_condition(ref, resolved, "Unknown", WAIT_PERIODS, POLL_SECONDS)
            assert IGNORE_DRIFT in k8s.get_resource_condition(ref, resolved)["reason"]
            wait_for_targets(elbv2_client, arn, set())
            k8s.patch_custom_resource(group, {"metadata": {"annotations": {IGNORE_DRIFT: "spec.targets"}}})
            assert k8s.wait_on_condition(ref, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
            wait_for_targets(elbv2_client, arn, {(ip, 80)})


@service_marker
def test_read_only_attachment_before_parent(elbv2_client, target_interface):
    name = random_suffix_name("tg-observed", 24)
    ip = target_interface["PrivateIpAddress"]
    child = attachment_manifest(name, ip)
    child["metadata"]["annotations"] = {"services.k8s.aws/read-only": "true"}
    with created_resource("targetgroupattachments", child) as ref:
        assert k8s.wait_on_condition(
            ref, condition.CONDITION_TYPE_REFERENCES_RESOLVED, "Unknown", WAIT_PERIODS, POLL_SECONDS
        )
        parent = group_manifest(name)
        parent["spec"]["targets"] = [{"id": ip, "port": 80}]
        with synced_resource("targetgroups", parent) as group:
            arn = k8s.get_resource(group)["status"]["ackResourceMetadata"]["arn"]
            assert k8s.wait_on_condition(ref, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
            assert k8s.get_resource(ref)["status"]["registration"]["targetGroupARN"] == arn
            delete_resource(ref)
            wait_for_targets(elbv2_client, arn, {(ip, 80)})


@service_marker
def test_adoption_fields_do_not_bypass_parent_ownership(
    elbv2_client, target_interface, ignore_field_drift_enabled
):
    name = random_suffix_name("tg-adopt", 24)
    ip = target_interface["PrivateIpAddress"]
    parent = group_manifest(name)
    parent["spec"]["targets"] = [{"id": ip, "port": 80}]
    with synced_resource("targetgroups", parent) as group:
        arn = k8s.get_resource(group)["status"]["ackResourceMetadata"]["arn"]
        wait_for_targets(elbv2_client, arn, {(ip, 80)})
        child = attachment_manifest(name, ip)
        child["metadata"]["annotations"] = {
            "services.k8s.aws/adoption-policy": "adopt",
            "services.k8s.aws/adoption-fields": json.dumps({"targetGroupARN": arn}),
        }
        # An annotation must also agree with an explicitly declared ARN.
        direct = attachment_manifest(name, ip)
        direct["metadata"]["annotations"] = child["metadata"]["annotations"]
        del direct["spec"]["targetGroupRef"]
        direct["spec"]["targetGroupARN"] = arn.rsplit("/", 1)[0] + "/0000000000000000"
        with created_resource("targetgroupattachments", direct) as ref:
            terminal = condition.CONDITION_TYPE_TERMINAL
            assert k8s.wait_on_condition(ref, terminal, "True", WAIT_PERIODS, POLL_SECONDS)
            assert "differs" in k8s.get_resource_condition(ref, terminal)["message"]
            rejected = k8s.get_resource(ref)
            assert not rejected["metadata"].get("finalizers")
            assert not rejected["status"].get("registration")
        wait_for_targets(elbv2_client, arn, {(ip, 80)})
        # ACK handles strict adoption before its read-only observation path.
        observer = attachment_manifest(name, ip)
        observer["metadata"]["annotations"] = {
            **child["metadata"]["annotations"], "services.k8s.aws/read-only": "true",
        }
        with created_resource("targetgroupattachments", observer) as ref:
            assert k8s.wait_on_condition(ref, SYNCED, "Unknown", WAIT_PERIODS, POLL_SECONDS)
            assert not k8s.get_resource(ref)["metadata"].get("finalizers")
        with created_resource("targetgroupattachments", child) as ref:
            assert k8s.wait_on_condition(ref, SYNCED, "Unknown", WAIT_PERIODS, POLL_SECONDS)
            pending = k8s.get_resource(ref)
            assert not pending["metadata"].get("finalizers")
            assert not pending["status"].get("registration")
            k8s.patch_custom_resource(group, {
                "metadata": {"annotations": {IGNORE_DRIFT: "spec.targets"}},
                "spec": {"targets": None},
            })
            assert k8s.wait_on_condition(ref, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
            adopted = k8s.get_resource(ref)
            assert adopted["metadata"]["annotations"]["services.k8s.aws/adopted"] == "true"
            assert adopted["spec"] == child["spec"]
        wait_for_targets(elbv2_client, arn, set())


@service_marker
def test_attachment_after_instance_termination(elbv2_client, ignore_field_drift_enabled):
    name = random_suffix_name("tg-terminate", 24)
    parent = group_manifest(name)
    parent["metadata"]["annotations"] = {IGNORE_DRIFT: "spec.targets"}
    parent["spec"]["targetType"] = "instance"
    with synced_resource("targetgroups", parent) as group:
        arn = k8s.get_resource(group)["status"]["ackResourceMetadata"]["arn"]
        # Keep the attachment until after EC2 confirms termination, even on a
        # failed assertion, then allow its finalizer to clean up the binding.
        with ExitStack() as cleanup:
            with running_target_instance(name) as instance_id:
                manifest = attachment_manifest(name, instance_id)
                child = cleanup.enter_context(created_resource("targetgroupattachments", manifest))
                assert k8s.wait_on_condition(child, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
                wait_for_targets(elbv2_client, arn, {(instance_id, 80)})
            selector = {"TargetGroupArn": arn, "Targets": [{"Id": instance_id}]}
            try:
                observed = elbv2_client.describe_target_health(**selector)["TargetHealthDescriptions"]
                logging.info("Target health after EC2 termination: %s", [item["TargetHealth"] for item in observed])
            except elbv2_client.exceptions.InvalidTargetException:
                logging.info("ELB reported InvalidTarget after EC2 termination")
        wait_for_targets(elbv2_client, arn, set())


@service_marker
def test_unmanaged_attachment_retargeted(elbv2_client, shared_target_group, target_interface):
    first, first_arn = shared_target_group
    ip = target_interface["PrivateIpAddress"]
    elbv2_client.register_targets(TargetGroupArn=first_arn, Targets=[{"Id": ip}])
    wait_for_targets(elbv2_client, first_arn, {(ip, 80)})
    parent = group_manifest(random_suffix_name("tg-retarget", 24))
    parent["metadata"]["annotations"] = {IGNORE_DRIFT: "spec.targets"}
    with synced_resource("targetgroups", parent) as second:
        second_arn = k8s.get_resource(second)["status"]["ackResourceMetadata"]["arn"]
        with created_resource("targetgroupattachments", attachment_manifest(first.name, ip)) as child:
            assert k8s.wait_on_condition(child, condition.CONDITION_TYPE_TERMINAL, "True", WAIT_PERIODS, POLL_SECONDS)
            unmanaged = k8s.get_resource(child)
            assert not unmanaged["metadata"].get("finalizers")
            assert not unmanaged["status"].get("registration")
            k8s.patch_custom_resource(child, {"spec": {"targetGroupRef": {"from": {"name": second.name}}}})
            wait_for_targets(elbv2_client, second_arn, {(ip, 80)})
            assert k8s.wait_on_condition(child, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
            assert k8s.get_resource(child)["status"]["registration"]["targetGroupARN"] == second_arn
        # Only the registration created by this CR may be deregistered.
        wait_for_targets(elbv2_client, first_arn, {(ip, 80)})
        wait_for_targets(elbv2_client, second_arn, set())


@service_marker
def test_attachment_follows_recreated_parent(elbv2_client, target_interface, ignore_field_drift_enabled):
    name = random_suffix_name("tg-replacement", 24)
    ip = target_interface["PrivateIpAddress"]
    parent = group_manifest(name)
    parent["metadata"]["annotations"] = {IGNORE_DRIFT: "spec.targets"}
    with synced_resource("targetgroups", parent) as original:
        old_arn = k8s.get_resource(original)["status"]["ackResourceMetadata"]["arn"]
        with synced_resource("targetgroupattachments", attachment_manifest(name, ip)) as child:
            wait_for_targets(elbv2_client, old_arn, {(ip, 80)})
            delete_resource(original)
            # Keep the Kubernetes name, replacing the underlying AWS group.
            parent["spec"]["name"] = random_suffix_name("tg-replacement", 24)
            with synced_resource("targetgroups", parent) as replacement:
                new_arn = k8s.get_resource(replacement)["status"]["ackResourceMetadata"]["arn"]
                assert old_arn != new_arn
                k8s.patch_custom_resource(child, {"metadata": {"annotations": {
                    "e2e.test.ack.aws.dev/reconcile-probe": "parent-replaced"
                }}})
                wait_for_targets(elbv2_client, new_arn, {(ip, 80)})
                assert k8s.wait_on_condition(child, SYNCED, "True", WAIT_PERIODS, POLL_SECONDS)
                assert k8s.get_resource(child)["status"]["registration"]["targetGroupARN"] == new_arn
                delete_resource(child)
                wait_for_targets(elbv2_client, new_arn, set())


@service_marker
@pytest.mark.parametrize("target", [{}, {"id": ""}, {"id": "test", "port": 65536}])
def test_attachment_rejects_invalid_target(target):
    manifest = attachment_manifest("parent", "test")
    manifest["spec"]["target"] = target
    ref = k8s.CustomResourceReference(
        CRD_GROUP, CRD_VERSION, "targetgroupattachments", manifest["metadata"]["name"], namespace=NAMESPACE
    )
    with pytest.raises(ApiException) as invalid:
        k8s.create_custom_resource(ref, manifest)
    assert invalid.value.status == 422
    assert "target" in invalid.value.body
