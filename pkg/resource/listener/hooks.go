package listener

import (
	"context"
	"fmt"
	"sort"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	ackrtlog "github.com/aws-controllers-k8s/runtime/pkg/runtime/log"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"k8s.io/apimachinery/pkg/api/equality"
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
	compareListenerAttributes(delta, a, b)
}

// compareListenerAttributes adds a delta entry when an attribute declared in
// the desired spec is missing or has another value in the latest (AWS) state.
// Attributes is compare.is_ignored in generator.yaml. Only declared attributes
// are managed; omitted ones are left as they are on AWS, as for TargetGroup.
func compareListenerAttributes(
	delta *ackcompare.Delta,
	a *resource,
	b *resource,
) {
	if listenerAttributesHaveDrifted(a.ko.Spec.Attributes, b.ko.Spec.Attributes) {
		delta.Add("Spec.Attributes", a.ko.Spec.Attributes, b.ko.Spec.Attributes)
	}
}

// listenerAttributesHaveDrifted returns true if any attribute declared in
// desired is missing from latest or has a different value there.
func listenerAttributesHaveDrifted(desired, latest []*svcapitypes.ListenerAttribute) bool {
	for _, d := range desired {
		if d == nil || d.Key == nil {
			continue
		}
		found := false
		for _, l := range latest {
			if l != nil && l.Key != nil && *l.Key == *d.Key {
				found = aws.ToString(l.Value) == aws.ToString(d.Value)
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// getListenerAttributes returns the attributes of the listener from AWS.
func (rm *resourceManager) getListenerAttributes(
	ctx context.Context,
	ko *svcapitypes.Listener,
) (attributes []*svcapitypes.ListenerAttribute, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.getListenerAttributes")
	defer func() { exit(err) }()

	if ko.Status.ACKResourceMetadata == nil || ko.Status.ACKResourceMetadata.ARN == nil {
		return nil, fmt.Errorf("listener ARN is not yet available")
	}
	var resp *svcsdk.DescribeListenerAttributesOutput
	resp, err = rm.sdkapi.DescribeListenerAttributes(ctx, &svcsdk.DescribeListenerAttributesInput{
		ListenerArn: (*string)(ko.Status.ACKResourceMetadata.ARN),
	})
	rm.metrics.RecordAPICall("READ_ONE", "DescribeListenerAttributes", err)
	if err != nil {
		return nil, err
	}
	attributes = []*svcapitypes.ListenerAttribute{}
	for _, attr := range resp.Attributes {
		attributes = append(attributes, &svcapitypes.ListenerAttribute{
			Key:   attr.Key,
			Value: attr.Value,
		})
	}
	return attributes, nil
}

// updateListenerAttributes pushes the attributes declared in the desired spec.
func (rm *resourceManager) updateListenerAttributes(
	ctx context.Context,
	desired *resource,
	latest *resource,
) error {
	if latest.ko.Status.ACKResourceMetadata == nil || latest.ko.Status.ACKResourceMetadata.ARN == nil {
		return fmt.Errorf("listener ARN is not yet available")
	}
	return rm.putListenerAttributes(ctx, (*string)(latest.ko.Status.ACKResourceMetadata.ARN), desired.ko.Spec.Attributes)
}

// putListenerAttributes calls ModifyListenerAttributes with the attributes
// that have a key. An empty value is sent as is: some attributes (the
// routing.http.response.* headers) are removed by setting them to "".
func (rm *resourceManager) putListenerAttributes(
	ctx context.Context,
	arn *string,
	attributes []*svcapitypes.ListenerAttribute,
) (err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.putListenerAttributes")
	defer func() { exit(err) }()

	input := &svcsdk.ModifyListenerAttributesInput{ListenerArn: arn}
	for _, attr := range attributes {
		if attr == nil || attr.Key == nil || *attr.Key == "" {
			continue
		}
		input.Attributes = append(input.Attributes, svcsdktypes.ListenerAttribute{
			Key:   attr.Key,
			Value: aws.String(aws.ToString(attr.Value)),
		})
	}
	if len(input.Attributes) == 0 {
		return nil
	}
	_, err = rm.sdkapi.ModifyListenerAttributes(ctx, input)
	rm.metrics.RecordAPICall("UPDATE", "ModifyListenerAttributes", err)
	return err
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
	if !equality.Semantic.DeepEqual(normalizeActions(desired), normalizeActions(observed)) {
		delta.Add("Spec.DefaultActions", desired, observed)
	}
}

// normalizeActions returns copies of actions in the form DescribeListeners
// returns them.
func normalizeActions(actions []*svcapitypes.Action) []*svcapitypes.Action {
	out := make([]*svcapitypes.Action, len(actions))
	for i, action := range actions {
		if action == nil {
			continue
		}
		c := action.DeepCopy()
		c.TargetGroupRef = nil
		if c.Order == nil {
			c.Order = aws.Int64(int64(i + 1))
		}
		normalizeForward(c)
		normalizeRedirect(c.RedirectConfig)
		normalizeFixedResponse(c.FixedResponseConfig)
		normalizeOIDC(c.AuthenticateOIDCConfig)
		normalizeCognito(c.AuthenticateCognitoConfig)
		out[i] = c
	}
	// DescribeListeners returns multiple actions in an order of its own,
	// neither declared nor by Order, so compare them sorted by Order.
	sort.SliceStable(out, func(i, j int) bool {
		var oi, oj int64
		if out[i] != nil {
			oi = aws.ToInt64(out[i].Order)
		}
		if out[j] != nil {
			oj = aws.ToInt64(out[j].Order)
		}
		return oi < oj
	})
	return out
}

// normalizeForward fills the forward members the service returns: a forward
// with only targetGroupARN comes back with a one-entry forwardConfig, a
// one-entry forwardConfig comes back with the action-level targetGroupARN,
// an unset weight is 1 and unset stickiness is disabled. Target groups are
// returned in ARN order, not declared order.
func normalizeForward(c *svcapitypes.Action) {
	if c.ForwardConfig == nil && c.TargetGroupARN != nil {
		c.ForwardConfig = &svcapitypes.ForwardActionConfig{
			TargetGroups: []*svcapitypes.TargetGroupTuple{{TargetGroupARN: c.TargetGroupARN}},
		}
	}
	fc := c.ForwardConfig
	if fc == nil {
		return
	}
	if fc.TargetGroupStickinessConfig == nil {
		fc.TargetGroupStickinessConfig = &svcapitypes.TargetGroupStickinessConfig{}
	}
	if fc.TargetGroupStickinessConfig.Enabled == nil {
		fc.TargetGroupStickinessConfig.Enabled = aws.Bool(false)
	}
	if !*fc.TargetGroupStickinessConfig.Enabled {
		fc.TargetGroupStickinessConfig.DurationSeconds = nil
	}
	for _, tg := range fc.TargetGroups {
		if tg == nil {
			continue
		}
		tg.TargetGroupRef = nil
		if tg.Weight == nil {
			tg.Weight = aws.Int64(1)
		}
	}
	sort.SliceStable(fc.TargetGroups, func(i, j int) bool {
		return targetGroupARN(fc.TargetGroups[i]) < targetGroupARN(fc.TargetGroups[j])
	})
	if c.TargetGroupARN == nil && len(fc.TargetGroups) == 1 && fc.TargetGroups[0] != nil {
		c.TargetGroupARN = fc.TargetGroups[0].TargetGroupARN
	}
}

func targetGroupARN(tg *svcapitypes.TargetGroupTuple) string {
	if tg == nil {
		return ""
	}
	return aws.ToString(tg.TargetGroupARN)
}

// normalizeRedirect fills the keyword the service returns for each unset
// redirect component.
func normalizeRedirect(r *svcapitypes.RedirectActionConfig) {
	if r == nil {
		return
	}
	if r.Protocol == nil {
		r.Protocol = aws.String("#{protocol}")
	}
	if r.Port == nil {
		r.Port = aws.String("#{port}")
	}
	if r.Host == nil {
		r.Host = aws.String("#{host}")
	}
	if r.Path == nil {
		r.Path = aws.String("/#{path}")
	}
	if r.Query == nil {
		r.Query = aws.String("#{query}")
	}
}

func normalizeFixedResponse(f *svcapitypes.FixedResponseActionConfig) {
	if f == nil {
		return
	}
	if f.ContentType == nil {
		f.ContentType = aws.String("text/plain")
	}
}

// normalizeOIDC fills the session defaults and drops the client secret, which
// the service never returns: a spec that changes only the secret produces no
// delta and the new secret only reaches AWS with another change.
func normalizeOIDC(o *svcapitypes.AuthenticateOIDCActionConfig) {
	if o == nil {
		return
	}
	o.ClientSecret = nil
	o.UseExistingClientSecret = nil
	if len(o.AuthenticationRequestExtraParams) == 0 {
		o.AuthenticationRequestExtraParams = nil
	}
	o.OnUnauthenticatedRequest, o.Scope, o.SessionCookieName, o.SessionTimeout = authDefaults(
		o.OnUnauthenticatedRequest, o.Scope, o.SessionCookieName, o.SessionTimeout)
}

func normalizeCognito(c *svcapitypes.AuthenticateCognitoActionConfig) {
	if c == nil {
		return
	}
	if len(c.AuthenticationRequestExtraParams) == 0 {
		c.AuthenticationRequestExtraParams = nil
	}
	c.OnUnauthenticatedRequest, c.Scope, c.SessionCookieName, c.SessionTimeout = authDefaults(
		c.OnUnauthenticatedRequest, c.Scope, c.SessionCookieName, c.SessionTimeout)
}

// authDefaults returns the authenticate-oidc and authenticate-cognito session
// members with the service defaults filled in.
func authDefaults(onUnauthenticated, scope, cookie *string, timeout *int64) (*string, *string, *string, *int64) {
	if onUnauthenticated == nil {
		onUnauthenticated = aws.String("authenticate")
	}
	if scope == nil {
		scope = aws.String("openid")
	}
	if cookie == nil {
		cookie = aws.String("AWSELBAuthSessionCookie")
	}
	if timeout == nil {
		timeout = aws.Int64(604800)
	}
	return onUnauthenticated, scope, cookie, timeout
}
