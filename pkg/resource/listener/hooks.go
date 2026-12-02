package listener

import (
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/aws-controllers-k8s/elbv2-controller/pkg/actions"
)

// customCheckRequiredFieldsMissingMethod returns true if there are any fields
// for the ReadOne Input shape that are required but not present in the
// resource's Spec or Status.
func (rm *resourceManager) customCheckRequiredFieldsMissingMethod(
	r *resource,
) bool {
	return r.Identifiers().ARN() == nil
}

func customPreCompare(
	delta *ackcompare.Delta,
	a *resource,
	b *resource,
) {
	customCompareDefaultActions(delta, a, b)
}

// customCompareDefaultActions compares DefaultActions in the form
// DescribeListeners reports them: both sides get the members the service
// fills in when the spec leaves them unset, target groups are sorted by ARN,
// and the members the service never returns (the k8s-only references and the
// OIDC client secret) are left out. A member removed from the spec then
// differs from the value still on the load balancer and reaches
// ModifyListener.
func customCompareDefaultActions(
	delta *ackcompare.Delta,
	a *resource,
	b *resource,
) {
	if a == nil || b == nil {
		return
	}
	desired := a.ko.Spec.DefaultActions
	observed := b.ko.Spec.DefaultActions
	if !equality.Semantic.DeepEqual(actions.Normalize(desired), actions.Normalize(observed)) {
		delta.Add("Spec.DefaultActions", desired, observed)
	}
}
