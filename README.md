# ACK service controller for Application Load Balancer (ELBv2)

This repository contains source code for the AWS Controllers for Kubernetes
(ACK) service controller for Application Load Balancer (ELBv2).

Please [log issues][ack-issues] and feedback on the main AWS Controllers for
Kubernetes Github project.

[ack-issues]: https://github.com/aws/aws-controllers-k8s/issues

## Manage one target alongside ECS or another controller

`TargetGroupAttachment` manages one registration. To use it with an
ACK-managed `TargetGroup`, enable the ELBv2 controller's alpha
`IgnoreFieldDrift` gate (Helm value `featureGates.IgnoreFieldDrift: true`).
Annotate the parent and omit `spec.targets` so ACK can continue managing
the group's health checks while ECS and attachments register their own targets.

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

Use `spec.targetGroupARN` in place of `targetGroupRef` to register with an
existing AWS target group. For targets that use a port, ELB uses the group
port when `target.port` is omitted. Supply `target.availabilityZone` when the
target type and network placement require it. Give each effective registration
a single owner, including when an explicit port or zone is equivalent to an
inferred one.

Deleting the attachment deregisters its target and waits for deregistration
to finish. To move a target to a different group or port, create a second
attachment, wait for the new target to become healthy, then delete the old
attachment. `ACK.ResourceSynced` on the attachment confirms registration.
Use ELB target health to check whether the target can receive traffic.

Keep the annotation and feature gate enabled while registrations are shared.
Removing the annotation or disabling the gate gives the parent control of
the entire list again. With `spec.targets` omitted, the next parent
reconciliation can deregister **every target**, including ECS tasks.

## Contributing

We welcome community contributions and pull requests.

See our [contribution guide](/CONTRIBUTING.md) for more information on how to
report issues, set up a development environment, and submit code.

We adhere to the [Amazon Open Source Code of Conduct][coc].

You can also learn more about our [Governance](/GOVERNANCE.md) structure.

[coc]: https://aws.github.io/code-of-conduct

## License

This project is [licensed](/LICENSE) under the Apache-2.0 License.
