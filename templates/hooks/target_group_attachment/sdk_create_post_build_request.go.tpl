    registration, err := desired.registration()
    if err != nil {
        return nil, err
    }
    // Persist the identity before the first AWS write. A retry or deletion can
    // then find this registration even if the referenced TargetGroup is gone.
    if desired.ko.Status.Registration == nil {
        ko := desired.ko.DeepCopy()
        ko.Status.Registration = registration.DeepCopy()
        return &resource{ko}, ackrequeue.Needed(fmt.Errorf("recording registration identity"))
    }
    input.Targets = sdkTargets(registration)
