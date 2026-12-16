    registration, err := desired.registration()
    if err != nil {
        return nil, err
    }
    // Persist the exact write identity first. An earlier unowned observation
    // may have recorded a different group for the same named reference.
    if !reflect.DeepEqual(desired.ko.Status.Registration, registration) {
        ko := desired.ko.DeepCopy()
        ko.Status.Registration = registration.DeepCopy()
        return &resource{ko}, ackrequeue.Needed(fmt.Errorf("recording registration identity"))
    }
    input.Targets = sdkTargets(registration)
