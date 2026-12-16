    if err == nil {
        ko := r.ko.DeepCopy()
        ko.Status.DeregistrationRequested = aws.Bool(true)
        return &resource{ko}, waitForDeregistration()
    }
    var groupGone *svcsdktypes.TargetGroupNotFoundException
    if errors.As(err, &groupGone) {
        return nil, nil
    }
    var invalidTarget *svcsdktypes.InvalidTargetException
    if errors.As(err, &invalidTarget) {
        // Confirm absence on the next DescribeTargetHealth before finalizing.
        return r, waitForDeregistration()
    }
