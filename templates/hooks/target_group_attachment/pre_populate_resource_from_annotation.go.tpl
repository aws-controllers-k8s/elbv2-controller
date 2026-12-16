    arn := r.ko.Spec.TargetGroupARN
    if annotated, ok := fields["targetGroupARN"]; ok && arn != nil && annotated != *arn {
        return fmt.Errorf("adoption targetGroupARN %q differs from target group %q selected by the spec", annotated, *arn)
    }
    if r.ko.Spec.TargetGroupRef != nil {
        // Keep the resolver's ARN. If resolution failed, ReadOne will retry
        // instead of adopting a registration from the annotation.
        return nil
    }
