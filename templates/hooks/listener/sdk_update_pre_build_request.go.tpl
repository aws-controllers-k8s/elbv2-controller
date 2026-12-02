	if delta.DifferentAt("Spec.Attributes") {
		if err := rm.updateListenerAttributes(ctx, desired, latest); err != nil {
			return nil, err
		}
	}

	if !delta.DifferentExcept("Spec.Attributes") {
		return desired, nil
	}
