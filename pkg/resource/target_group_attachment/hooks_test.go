// Copyright Amazon.com Inc. or its affiliates. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License"). You may
// not use this file except in compliance with the License. A copy of the
// License is located at
//
//     http://aws.amazon.com/apache2.0/
//
// or in the "license" file accompanying this file. This file is distributed
// on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either
// express or implied. See the License for the specific language governing
// permissions and limitations under the License.

package target_group_attachment

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRegistrationIdentity(t *testing.T) {
	ko := &svcapitypes.TargetGroupAttachment{
		Spec: svcapitypes.TargetGroupAttachmentSpec{
			TargetGroupARN: aws.String("group-1"),
			Target:         &svcapitypes.TargetDescription{ID: aws.String("10.0.1.25")},
		},
	}
	r := &resource{ko}
	bound, err := r.registration()
	require.NoError(t, err)
	ko.Status.Registration = bound.DeepCopy()
	assert.Equal(t, []svcsdktypes.TargetDescription{{Id: ko.Spec.Target.ID}}, sdkTargets(bound))

	// The same reference name can later resolve to a different AWS group.
	ko.Spec.TargetGroupARN = aws.String("group-2")
	_, err = r.registration()
	require.Error(t, err)
	ko.Spec.TargetGroupARN = bound.TargetGroupARN
	ko.Spec.Target.Port = aws.Int64(8081)
	_, err = r.registration()
	require.Error(t, err)

	// The user can remove the parent CR or the spec before finalization.
	now := metav1.Now()
	ko.DeletionTimestamp = &now
	ko.Spec = svcapitypes.TargetGroupAttachmentSpec{}
	got, err := r.registration()
	require.NoError(t, err)
	assert.Equal(t, bound, got)
}

func TestExplicitRegistrationTarget(t *testing.T) {
	target := &svcapitypes.TargetDescription{
		ID: aws.String("10.0.1.25"), Port: aws.Int64(8081), AvailabilityZone: aws.String("all"),
	}
	r := &resource{&svcapitypes.TargetGroupAttachment{
		Spec: svcapitypes.TargetGroupAttachmentSpec{TargetGroupARN: aws.String("group-1"), Target: target},
	}}
	registration, err := r.registration()
	require.NoError(t, err)
	assert.Equal(t, []svcsdktypes.TargetDescription{{
		Id: target.ID, Port: aws.Int32(8081), AvailabilityZone: target.AvailabilityZone,
	}}, sdkTargets(registration))

	// Conversion to the SDK's int32 must never alias a different target port.
	target.Port = aws.Int64(1<<32 + 80)
	_, err = r.registration()
	require.Error(t, err)
	target.Port = nil
	target.ID = nil
	_, err = r.registration()
	require.Error(t, err)
}

func TestReadRegistrationWithELBDefaults(t *testing.T) {
	const arn = "arn:aws:elasticloadbalancing:us-west-2:123456789012:targetgroup/example/1234567890abcdef"
	const id = "10.0.1.25"
	const response = `<DescribeTargetHealthResponse><DescribeTargetHealthResult>
		<TargetHealthDescriptions><member>
			<Target><Id>10.0.1.25</Id><Port>80</Port><AvailabilityZone>us-west-2a</AvailabilityZone></Target>
			<TargetHealth><State>unused</State><Reason>Target.NotInUse</Reason></TargetHealth>
		</member></TargetHealthDescriptions>
	</DescribeTargetHealthResult></DescribeTargetHealthResponse>`
	client := svcsdk.New(svcsdk.Options{
		Region:      "us-west-2",
		Credentials: aws.AnonymousCredentials{},
		HTTPClient: smithyhttp.ClientDoFunc(func(req *http.Request) (*http.Response, error) {
			require.NoError(t, req.ParseForm())
			require.Equal(t, "DescribeTargetHealth", req.PostForm.Get("Action"))
			require.Equal(t, arn, req.PostForm.Get("TargetGroupArn"))
			require.Equal(t, id, req.PostForm.Get("Targets.member.1.Id"))
			assert.False(t, req.PostForm.Has("Targets.member.1.Port"))
			assert.False(t, req.PostForm.Has("Targets.member.1.AvailabilityZone"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(response)),
			}, nil
		}),
	})
	rm := &resourceManager{sdkapi: client, metrics: ackmetrics.NewMetrics("elbv2")}
	ko := &svcapitypes.TargetGroupAttachment{Spec: svcapitypes.TargetGroupAttachmentSpec{
		TargetGroupARN: aws.String(arn),
		Target:         &svcapitypes.TargetDescription{ID: aws.String(id)},
	}}
	desired := &resource{ko}
	observed, err := rm.findRegistration(context.Background(), desired)
	require.NoError(t, err)
	assert.Empty(t, newResourceDelta(desired, observed).Differences)
	assert.Equal(t, &svcapitypes.TargetGroupRegistration{
		TargetGroupARN: aws.String(arn), ID: aws.String(id),
	}, observed.ko.Status.Registration)
}

func TestRegistrationState(t *testing.T) {
	for _, tc := range []struct {
		name              string
		state             svcsdktypes.TargetHealthStateEnum
		reason            svcsdktypes.TargetHealthReasonEnum
		missing, draining bool
	}{
		{name: "absent", state: svcsdktypes.TargetHealthStateEnumUnused, reason: svcsdktypes.TargetHealthReasonEnumNotRegistered, missing: true},
		{name: "unattached group", state: svcsdktypes.TargetHealthStateEnumUnused, reason: svcsdktypes.TargetHealthReasonEnumNotInUse},
		{name: "initial health checks", state: svcsdktypes.TargetHealthStateEnumInitial},
		{name: "unhealthy target", state: svcsdktypes.TargetHealthStateEnumUnhealthy},
		{name: "unhealthy target draining connections", state: svcsdktypes.TargetHealthStateEnumUnhealthyDraining},
		{name: "deregistering", state: svcsdktypes.TargetHealthStateEnumDraining, draining: true},
		{name: "deregistration in progress", reason: svcsdktypes.TargetHealthReasonEnumDeregistrationInProgress, draining: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := registrationState([]svcsdktypes.TargetHealthDescription{{
				TargetHealth: &svcsdktypes.TargetHealth{State: tc.state, Reason: tc.reason},
			}})
			switch {
			case tc.missing:
				assert.ErrorIs(t, err, ackerr.NotFound)
			case tc.draining:
				var retry *ackrequeue.RequeueNeededAfter
				assert.ErrorAs(t, err, &retry)
			default:
				assert.NoError(t, err)
			}
		})
	}
	assert.ErrorIs(t, registrationState(nil), ackerr.NotFound)
	for _, entries := range [][]svcsdktypes.TargetHealthDescription{{{}}, {{}, {}}} {
		err := registrationState(entries)
		require.Error(t, err)
		assert.False(t, errors.Is(err, ackerr.NotFound))
	}
}
