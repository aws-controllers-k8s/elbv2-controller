    if _, serviceError := ackerr.AWSError(err); serviceError {
        rm.metrics.RecordAPICall("CREATE", "RegisterTargets", err)
        // An earlier SDK attempt may have registered the target even when its
        // final attempt was rejected. Returning the raw APIError would drop
        // the finalizer. A plain error preserves the diagnostic and lets the
        // workqueue rate-limit retries, each starting with a fresh read.
        return desired, fmt.Errorf("checking registration after RegisterTargets failed: %v", err)
    }
