# ACK service controller for Application Load Balancer (ELBv2)

This repository contains source code for the AWS Controllers for Kubernetes
(ACK) service controller for Application Load Balancer (ELBv2).

Please [log issues][ack-issues] and feedback on the main AWS Controllers for
Kubernetes Github project.

[ack-issues]: https://github.com/aws/aws-controllers-k8s/issues

## Manage one target alongside ECS or another controller

`TargetGroupAttachment` manages one registration. Before sharing a writable
ACK `TargetGroup`, enable the controller's alpha `IgnoreFieldDrift` gate
(Helm value `featureGates.IgnoreFieldDrift: true`), annotate the group as
shown below, and omit `spec.targets`. Keep the gate and annotation in place.
Removing either lets the parent reconcile the entire list. With the list
omitted it can deregister **every target**, including ECS tasks.

A writable attachment using `targetGroupRef` waits for the referenced group
to allow shared registrations. Ordinary reconciliation reports the required
setting in `ACK.ReferencesResolved`. Strict adoption (`adopt`) also waits,
including on a read-only attachment. A read-only attachment without strict
adoption can observe any parent. If separate controller deployments reconcile
the attachment and its parent, enable the gate on both deployments.

```yaml
apiVersion: elbv2.services.k8s.aws/v1alpha1
kind: TargetGroup
metadata:
  name: checkout
  annotations:
    services.k8s.aws/ignore-field-drift: spec.targets
spec:
  name: checkout
  vpcID: vpc-0123456789abcdef0 # Replace with your VPC ID
  targetType: ip
  protocol: HTTP
  port: 80
---
apiVersion: elbv2.services.k8s.aws/v1alpha1
kind: TargetGroupAttachment
metadata:
  name: checkout-static
spec:
  targetGroupRef:
    from:
      name: checkout
  target:
    id: 10.0.1.25 # Replace with your target IP
```

Use `spec.targetGroupARN` for an existing AWS target group. With a direct
ARN the attachment cannot check a parent CR. If another controller manages
that group, configure that controller to leave shared registrations alone.
For targets that use a port, ELB uses the group port when `target.port` is
omitted. Supply `target.availabilityZone` when the target type and network
placement require it.

Give each effective registration (group, target ID, port and applicable zone)
one owner. Two attachments created concurrently can both report synced for
the same registration, including when one specifies a port or zone that ELB
infers for the other. Deleting either deregisters the shared target. Creating
an attachment for an existing registration requires explicit adoption. With
the `adopt` policy, the ARN in the adoption fields must match the group selected
by the spec. Avoid attaching an IP that ECS can reuse for one of its tasks.
ELB cannot distinguish the new task from the previous owner
of the same registration.

Deleting the attachment deregisters its target and waits for deregistration
to finish. To move a target to a different group or port, create a second
attachment, wait for the new target to become healthy, then delete the old
attachment. If a named parent is recreated or the reference selects a different
group, a writable attachment waits until its old registration is gone and the
replacement slot is empty, then registers in the new group. While either slot
is occupied, the condition identifies both groups. Reserve the replacement
registration for that attachment throughout the move. Deletion still uses the
binding in `status.registration`. An explicitly adopted registration stays
bound to its original group and requires a new attachment to adopt a replacement.
If adoption overlaps deletion and recreation under the same Kubernetes name,
ACK checks the saved attachment UID and target selector. A missing UID, a
different UID or an incomplete selector requires deleting and recreating the
attachment. Deleting it leaves the target registered. To take over that
registration, set the adoption policy on the replacement.

`ACK.ResourceSynced=True` reports membership at the last reconciliation.
Use ELB target health to check whether the target can receive traffic.
Changes in ELB do not trigger a Kubernetes watch event. The controller's
default resync period is 10 hours. For example, set the Helm value
`reconcile.resourceResyncPeriods.TargetGroupAttachment` to `300` for a
five-minute interval. Each periodic check calls `DescribeTargetHealth`
once per attachment.

## Contributing

We welcome community contributions and pull requests.

See our [contribution guide](/CONTRIBUTING.md) for more information on how to
report issues, set up a development environment, and submit code.

We adhere to the [Amazon Open Source Code of Conduct][coc].

You can also learn more about our [Governance](/GOVERNANCE.md) structure.

[coc]: https://aws.github.io/code-of-conduct

## License

This project is [licensed](/LICENSE) under the Apache-2.0 License.
