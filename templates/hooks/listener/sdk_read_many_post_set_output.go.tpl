	// Set listener attributes
	ko.Spec.Attributes, err = rm.getListenerAttributes(ctx, ko)
	if err != nil {
		return nil, err
	}
