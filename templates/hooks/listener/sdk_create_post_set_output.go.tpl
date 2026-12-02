	// The listener exists now; set its attributes in the same pass. An error is wrapped as a post-create failure.
	if len(ko.Spec.Attributes) > 0 {
		if err = rm.putListenerAttributes(ctx, (*string)(ko.Status.ACKResourceMetadata.ARN), ko.Spec.Attributes); err != nil {
			return nil, err
		}
	}
