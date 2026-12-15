    registration, err := r.registration()
    if err != nil {
        return nil, err
    }
    input.TargetGroupArn = registration.TargetGroupARN
    input.Targets = sdkTargets(registration)
