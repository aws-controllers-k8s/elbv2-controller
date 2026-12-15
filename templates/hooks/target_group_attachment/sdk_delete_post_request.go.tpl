    if err == nil {
        // Keep the finalizer until ELB has finished draining this registration.
        return r, waitForDeregistration()
    }
    var groupGone *svcsdktypes.TargetGroupNotFoundException
    if errors.As(err, &groupGone) {
        return nil, nil
    }
