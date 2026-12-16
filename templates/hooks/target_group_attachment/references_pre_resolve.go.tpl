    if err != nil {
        // Strict ARN-only adoption persists the binding and finalizer before
        // ACK patches the populated spec. Recover across an interrupted patch.
        if ko.Spec.TargetGroupARN == nil && ko.Spec.TargetGroupRef == nil && ackrt.IsAdopted(res) && (&resourceDescriptor{}).IsManaged(res) && validBinding(ko) {
            ko = ko.DeepCopy()
            ko.Spec.TargetGroupARN = ko.Status.Registration.TargetGroupARN
            return &resource{ko}, false, nil
        }
        // Strict adoption and read-only reconciliation can continue after a
        // reference error. Never pass an unverified ARN alongside a reference.
        ko.Spec.TargetGroupARN = nil
        return &resource{ko}, ko.Spec.TargetGroupRef != nil, err
    }
    apiReader = rm.targetGroupReader(apiReader, res)
