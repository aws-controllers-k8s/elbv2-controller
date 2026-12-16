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
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	"github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	ackcache "github.com/aws-controllers-k8s/runtime/pkg/runtime/cache"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRegistrationIdentity(t *testing.T) {
	ko := &svcapitypes.TargetGroupAttachment{
		ObjectMeta: metav1.ObjectMeta{UID: testUID},
		Spec: svcapitypes.TargetGroupAttachmentSpec{
			TargetGroupARN: aws.String("group-1"),
			Target:         &svcapitypes.TargetDescription{ID: aws.String("10.0.1.25")},
		},
	}
	r := &resource{ko}
	(&resourceDescriptor{}).MarkManaged(r)
	bound, err := r.registration()
	require.NoError(t, err)
	ko.Status.Registration = bound.DeepCopy()
	assert.Equal(t, []svcsdktypes.TargetDescription{{Id: ko.Spec.Target.ID}}, sdkTargets(bound))

	// A directly declared ARN must continue to match the saved identity.
	ko.Spec.TargetGroupARN = aws.String("group-2")
	_, err = r.registration()
	var terminal *ackerr.TerminalError
	require.ErrorAs(t, err, &terminal)
	assert.ErrorContains(t, err, "group-1")
	assert.ErrorContains(t, err, "group-2")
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

const (
	testGroupARN = "arn:aws:elasticloadbalancing:us-west-2:123456789012:targetgroup/example/1234567890abcdef"
	testTargetID = "10.0.1.25"
	testUID      = "original-uid"
)

func attachment() *resource {
	return &resource{&svcapitypes.TargetGroupAttachment{
		ObjectMeta: metav1.ObjectMeta{UID: testUID},
		Spec: svcapitypes.TargetGroupAttachmentSpec{
			TargetGroupARN: aws.String(testGroupARN),
			Target:         &svcapitypes.TargetDescription{ID: aws.String(testTargetID)},
		},
	}}
}

type elbCall struct {
	action, result, errorCode string
	port, zone, groupARN      string
	statusCode                int
}

// Exercise the real SDK serializer and modeled errors. Each request must use
// the expected single registration, in order, including omitted defaults.
func mockELB(t *testing.T, calls ...elbCall) *resourceManager {
	t.Helper()
	t.Cleanup(func() { assert.Empty(t, calls, "expected additional ELB requests") })
	client := svcsdk.New(svcsdk.Options{
		Region:      "us-west-2",
		Credentials: aws.AnonymousCredentials{},
		Retryer:     aws.NopRetryer{},
		HTTPClient: smithyhttp.ClientDoFunc(func(req *http.Request) (*http.Response, error) {
			require.NoError(t, req.ParseForm())
			require.NotEmpty(t, calls, "unexpected request: %s", req.PostForm)
			call := calls[0]
			calls = calls[1:]
			require.Equal(t, call.action, req.PostForm.Get("Action"))
			arn := call.groupARN
			if arn == "" {
				arn = testGroupARN
			}
			require.Equal(t, arn, req.PostForm.Get("TargetGroupArn"))
			require.Equal(t, testTargetID, req.PostForm.Get("Targets.member.1.Id"))
			assert.False(t, req.PostForm.Has("Targets.member.2.Id"))
			assert.Equal(t, call.port, req.PostForm.Get("Targets.member.1.Port"))
			assert.Equal(t, call.zone, req.PostForm.Get("Targets.member.1.AvailabilityZone"))
			code := http.StatusOK
			body := fmt.Sprintf("<%[1]sResponse><%[1]sResult>%[2]s</%[1]sResult></%[1]sResponse>", call.action, call.result)
			if call.errorCode != "" {
				code = http.StatusBadRequest
				if call.statusCode != 0 {
					code = call.statusCode
				}
				body = fmt.Sprintf("<ErrorResponse><Error><Code>%s</Code><Message>test error</Message></Error></ErrorResponse>", call.errorCode)
			}
			return &http.Response{
				StatusCode: code,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	})
	return &resourceManager{sdkapi: client, metrics: ackmetrics.NewMetrics("elbv2")}
}

func describe(state, reason string) elbCall {
	return elbCall{action: "DescribeTargetHealth", result: fmt.Sprintf(`<TargetHealthDescriptions><member>
		<Target><Id>%s</Id><Port>80</Port><AvailabilityZone>us-west-2a</AvailabilityZone></Target>
		<TargetHealth><State>%s</State><Reason>%s</Reason></TargetHealth>
		</member></TargetHealthDescriptions>`, testTargetID, state, reason)}
}

func TestReadRegistrationWithELBDefaults(t *testing.T) {
	rm := mockELB(t, describe("unused", "Target.NotInUse"))
	desired := attachment()
	(&resourceDescriptor{}).MarkManaged(desired)
	desired.ko.Status.Registration, _ = desired.registration()
	observed, err := rm.findRegistration(context.Background(), desired)
	require.NoError(t, err)
	assert.Empty(t, newResourceDelta(desired, observed).Differences)
	assert.Equal(t, &svcapitypes.TargetGroupRegistration{
		AttachmentUID:  aws.String(testUID),
		TargetGroupARN: aws.String(testGroupARN), ID: aws.String(testTargetID),
	}, observed.ko.Status.Registration)

	unmanaged := attachment()
	rm = mockELB(t, describe("unused", "Target.NotInUse"))
	observed, err = rm.findRegistration(t.Context(), unmanaged)
	require.NoError(t, err)
	require.Nil(t, observed.ko.Status.Registration, "a plain unmanaged read cannot claim the registration")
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
			}}, true)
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
	assert.ErrorIs(t, registrationState(nil, true), ackerr.NotFound)
	for _, entries := range [][]svcsdktypes.TargetHealthDescription{{{}}, {{}, {}}} {
		err := registrationState(entries, true)
		require.Error(t, err)
		assert.False(t, errors.Is(err, ackerr.NotFound))
	}
}

func TestCreatePersistsIdentityBeforeRegister(t *testing.T) {
	desired := attachment()
	desired.ko.Spec.Target.Port = aws.Int64(8081)
	desired.ko.Spec.Target.AvailabilityZone = aws.String("all")
	noWrites := mockELB(t)
	var pending *resource
	for i := 0; i < 2; i++ {
		// A lost status patch must replay just the first phase.
		var err error
		pending, err = noWrites.sdkCreate(t.Context(), desired)
		var retry *ackrequeue.RequeueNeeded
		require.ErrorAs(t, err, &retry)
		require.Nil(t, desired.ko.Status.Registration)
		require.Equal(t, &svcapitypes.TargetGroupRegistration{
			AttachmentUID:  aws.String(testUID),
			TargetGroupARN: aws.String(testGroupARN), ID: aws.String(testTargetID),
			Port: aws.Int64(8081), AvailabilityZone: aws.String("all"),
		}, pending.ko.Status.Registration)
	}
	rm := mockELB(t, elbCall{action: "RegisterTargets", port: "8081", zone: "all"})
	_, err := rm.sdkCreate(t.Context(), pending)
	require.NoError(t, err)

	now := metav1.Now()
	desired.ko.DeletionTimestamp = &now
	_, err = noWrites.findRegistration(t.Context(), desired)
	require.ErrorIs(t, err, ackerr.NotFound)
}

func TestUnmanagedReadDropsObservationBeforeTakingOwnership(t *testing.T) {
	// The old ARN may be present after an unmanaged or read-only reconciliation.
	// ACK patches its finalizer before calling Create. Deletion can interrupt
	// that call, so even the finalizer must wait for the stale status to clear.
	for _, policy := range []string{"", "adopt-or-create"} {
		t.Run("policy="+policy, func(t *testing.T) {
			r := attachment()
			r.ko.Status.Registration, _ = r.registration()
			r.ko.Status.Registration.TargetGroupARN = aws.String("foreign-group")
			r.ko.Spec.TargetGroupRef = reference("parent")
			if policy != "" {
				r.ko.Annotations = map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: policy}
			}
			absent := describe("unused", "Target.NotRegistered")
			rm := mockELB(t, absent, absent, absent)
			rm.cfg.FeatureGates = featuregate.GetDefaultFeatureGates()
			for range 2 {
				// Replay with the original object as if the status patch failed.
				latest, err := rm.ReadOne(t.Context(), r)
				var retry *ackrequeue.RequeueNeeded
				require.ErrorAs(t, err, &retry)
				require.Nil(t, latest.(*resource).ko.Status.Registration)
				require.Empty(t, r.ko.Finalizers)
				require.Equal(t, "foreign-group", *r.ko.Status.Registration.TargetGroupARN)
			}
			r.ko.Status.Registration = nil
			_, err := rm.ReadOne(t.Context(), r)
			require.ErrorIs(t, err, ackerr.NotFound, "ACK may now add the finalizer")
			(&resourceDescriptor{}).MarkManaged(r)
			_, err = rm.sdkCreate(t.Context(), r)
			var retry *ackrequeue.RequeueNeeded
			require.ErrorAs(t, err, &retry, "persist B before the first ELB write")
			now := metav1.Now()
			r.ko.DeletionTimestamp = &now
			_, err = rm.ReadOne(t.Context(), r)
			require.ErrorIs(t, err, ackerr.NotFound, "deletion before the binding patch must touch neither group")
		})
	}
}

func TestCreateReplacesStaleBindingBeforeWrite(t *testing.T) {
	r := attachment()
	r.ko.Status.Registration, _ = r.registration()
	r.ko.Status.Registration.TargetGroupARN = aws.String("foreign-group")
	r.ko.Spec.TargetGroupRef = reference("parent")
	(&resourceDescriptor{}).MarkManaged(r)
	rm := mockELB(t)
	latest, err := rm.sdkCreate(t.Context(), r)
	var retry *ackrequeue.RequeueNeeded
	require.ErrorAs(t, err, &retry)
	require.Equal(t, testGroupARN, *latest.ko.Status.Registration.TargetGroupARN)
	require.Equal(t, "foreign-group", *r.ko.Status.Registration.TargetGroupARN)
}

func TestReplacementObjectCannotUsePreviousUID(t *testing.T) {
	old := attachment()
	old.ko.Annotations = map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt"}
	rm := mockELB(t, describe("healthy", ""))
	rm.cfg.FeatureGates = featuregate.GetDefaultFeatureGates()
	observed, err := rm.findRegistration(t.Context(), old)
	require.NoError(t, err)
	require.Equal(t, testUID, *observed.ko.Status.Registration.AttachmentUID)

	// ACK can patch the old status and adoption metadata onto a same-name
	// replacement. Even a replacement requesting the same target cannot use it.
	replacement := observed.DeepCopy().(*resource)
	replacement.ko.UID = "replacement-uid"
	cleared, err := rm.findRegistration(t.Context(), replacement)
	var retry *ackrequeue.RequeueNeeded
	require.ErrorAs(t, err, &retry)
	require.Nil(t, cleared.ko.Status.Registration, "without a finalizer the observation can be discarded")
	(&resourceDescriptor{}).MarkManaged(replacement)
	(&resourceDescriptor{}).MarkAdopted(replacement)
	_, err = rm.ReadOne(t.Context(), replacement)
	require.ErrorIs(t, err, ackerr.Terminal)
	_, err = rm.sdkCreate(t.Context(), replacement)
	var terminal *ackerr.TerminalError
	require.ErrorAs(t, err, &terminal)

	now := metav1.Now()
	replacement.ko.DeletionTimestamp = &now
	_, err = rm.ReadOne(t.Context(), replacement)
	require.ErrorIs(t, err, ackerr.NotFound, "the finalizer can be removed without an ELB request")
	_, err = rm.sdkDelete(t.Context(), replacement)
	require.ErrorIs(t, err, ackerr.NotFound)
}

func TestIncompleteBindingNeverAuthorizesDeletion(t *testing.T) {
	for _, tc := range []struct {
		name string
		omit func(*svcapitypes.TargetGroupRegistration)
	}{
		{"missing UID with complete selector", func(b *svcapitypes.TargetGroupRegistration) { b.AttachmentUID = nil }},
		{"missing ID", func(b *svcapitypes.TargetGroupRegistration) { b.ID = nil }},
		{"missing ARN", func(b *svcapitypes.TargetGroupRegistration) { b.TargetGroupARN = nil }},
		{"invalid port", func(b *svcapitypes.TargetGroupRegistration) { b.Port = aws.Int64(1<<32 + 80) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := attachment()
			r.ko.Status.Registration, _ = r.registration()
			tc.omit(r.ko.Status.Registration)
			rm := mockELB(t)
			(&resourceDescriptor{}).MarkManaged(r)
			_, err := rm.ReadOne(t.Context(), r)
			require.ErrorIs(t, err, ackerr.Terminal)
			now := metav1.Now()
			r.ko.DeletionTimestamp = &now
			_, err = rm.ReadOne(t.Context(), r)
			require.ErrorIs(t, err, ackerr.NotFound)
			_, err = rm.sdkDelete(t.Context(), r)
			require.ErrorIs(t, err, ackerr.NotFound)
		})
	}
}

type testService struct{ acktypes.ServiceController }

func (testService) GetMetadata() acktypes.ServiceControllerMetadata {
	return acktypes.ServiceControllerMetadata{}
}

func TestReconcileAfterAmbiguousRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, lastError   string
		applied, sdkRetry bool
	}{
		{"server error after write", "InternalFailure", true, false},
		{"server error before write", "InternalFailure", false, false},
		{"write applied before SDK retry throttled", "Throttling", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			absent, present := describe("unused", "Target.NotRegistered"), describe("healthy", "")
			calls := []elbCall{absent, {action: "RegisterTargets", statusCode: 500, errorCode: "InternalFailure"}}
			if tc.sdkRetry {
				calls = append(calls, elbCall{action: "RegisterTargets", errorCode: "Throttling"})
			}
			if !tc.applied {
				calls = append(calls, absent, elbCall{action: "RegisterTargets"})
			}
			rm := mockELB(t, append(calls, present)...)
			if tc.sdkRetry {
				options := rm.sdkapi.Options()
				options.Retryer = retry.NewStandard(func(o *retry.StandardOptions) {
					o.MaxAttempts = 2
					o.MaxBackoff = time.Millisecond
				})
				rm.sdkapi = svcsdk.New(options)
			}
			r := attachment()
			r.ko.Namespace, r.ko.Name = "default", "attachment"
			r.ko.Status.Registration, _ = r.registration()
			(&resourceDescriptor{}).MarkManaged(r)
			scheme := runtime.NewScheme()
			require.NoError(t, svcapitypes.AddToScheme(scheme))
			kc := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(r.ko).WithObjects(r.ko).Build()
			rec := ackrt.NewReconcilerWithClient(testService{}, kc, newResourceManagerFactory(), logr.Discard(), rm.cfg, rm.metrics, ackcache.Caches{}, nil)
			latest, err := rec.Sync(t.Context(), rm, r)
			require.ErrorContains(t, err, tc.lastError)
			result, retryErr := rec.HandleReconcileError(t.Context(), r, latest, err)
			require.ErrorIs(t, retryErr, err, "return the error to the workqueue for rate-limited retry")
			require.Zero(t, result.RequeueAfter)
			stored := &svcapitypes.TargetGroupAttachment{}
			require.NoError(t, kc.Get(t.Context(), client.ObjectKeyFromObject(r.ko), stored))
			require.Contains(t, stored.Finalizers, FinalizerString)
			require.Equal(t, r.ko.Status.Registration, stored.Status.Registration)
			_, err = rec.Sync(t.Context(), rm, &resource{stored})
			require.NoError(t, err)
		})
	}
	for _, code := range []string{"AccessDenied", "InvalidTarget", "ValidationError", "TooManyTargets"} {
		t.Run(code, func(t *testing.T) {
			r := attachment()
			r.ko.Status.Registration, _ = r.registration()
			rm := mockELB(t, elbCall{action: "RegisterTargets", errorCode: code})
			_, err := rm.Create(t.Context(), r)
			require.ErrorContains(t, err, code)
			var fixedDelay *ackrequeue.RequeueNeededAfter
			require.NotErrorAs(t, err, &fixedDelay)
			_, dropsFinalizer := ackerr.AWSError(err)
			require.False(t, dropsFinalizer)
		})
	}
}

func TestReplacementWaitsForBothRegistrations(t *testing.T) {
	const replacement = "arn:aws:elasticloadbalancing:us-west-2:123456789012:targetgroup/replacement/0123456789abcdef"
	absent := describe("unused", "Target.NotRegistered")
	active := describe("healthy", "")
	draining := describe("draining", "Target.DeregistrationInProgress")
	gone := elbCall{action: "DescribeTargetHealth", errorCode: "TargetGroupNotFound"}
	denied := elbCall{action: "DescribeTargetHealth", errorCode: "AccessDenied"}
	inReplacement := func(call elbCall) elbCall { call.groupARN = replacement; return call }
	for _, tc := range []struct {
		name  string
		calls []elbCall
		want  string
		ready bool
	}{
		{"old target active", []elbCall{active}, "still registered", false},
		{"old target draining", []elbCall{draining}, "still registered", false},
		{"old read denied", []elbCall{denied}, "AccessDenied", false},
		{"new group absent", []elbCall{gone, inReplacement(gone)}, "TargetGroupNotFound", false},
		{"new read denied", []elbCall{gone, inReplacement(denied)}, "AccessDenied", false},
		{"new target occupied", []elbCall{absent, inReplacement(active)}, "already registered", false},
		{"new target draining", []elbCall{absent, inReplacement(draining)}, "already registered", false},
		{"old group removed", []elbCall{gone, inReplacement(absent)}, "preparing to register", true},
		{"old target removed", []elbCall{absent, inReplacement(absent)}, "preparing to register", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := attachment()
			r.ko.Status.Registration, _ = r.registration()
			r.ko.Spec.TargetGroupRef = reference("parent")
			r.ko.Spec.TargetGroupARN = aws.String(replacement)
			(&resourceDescriptor{}).MarkManaged(r)
			rm := mockELB(t, tc.calls...)
			latest, err := rm.ReadOne(t.Context(), r)
			require.ErrorContains(t, err, tc.want)
			if tc.ready {
				require.Nil(t, latest.(*resource).ko.Status.Registration)
				// Another owner appeared in the replacement after the status patch.
				next := mockELB(t, inReplacement(active))
				_, err := next.ReadOne(t.Context(), latest)
				require.ErrorContains(t, err, "before this attachment could register")
				now := metav1.Now()
				latest.(*resource).ko.DeletionTimestamp = &now
				_, err = next.ReadOne(t.Context(), latest)
				require.ErrorIs(t, err, ackerr.NotFound)
			} else {
				require.Equal(t, testGroupARN, *latest.(*resource).ko.Status.Registration.TargetGroupARN)
			}
		})
	}
}

func TestReplacementAdoptionAndObservation(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		adopted, managed, readOnly, requestAdoption bool
		directARN                                   bool
	}{
		{name: "adopted", adopted: true, managed: true},
		{name: "managed switched to read-only", managed: true, readOnly: true},
		{name: "passive observer", readOnly: true},
		{name: "unowned observation followed by strict adoption", requestAdoption: true},
		{name: "unowned observation followed by strict adoption by ARN", requestAdoption: true, directARN: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := attachment()
			r.ko.Status.Registration, _ = r.registration()
			if !tc.directARN {
				r.ko.Spec.TargetGroupRef = reference("parent")
			}
			r.ko.Spec.TargetGroupARN = aws.String("replacement")
			r.ko.Annotations = map[string]string{}
			if tc.managed {
				(&resourceDescriptor{}).MarkManaged(r)
			}
			if tc.adopted {
				r.ko.Annotations[ackv1alpha1.AnnotationAdopted] = "true"
			}
			if tc.readOnly {
				r.ko.Annotations[ackv1alpha1.AnnotationReadOnly] = "true"
			}
			if tc.requestAdoption {
				r.ko.Annotations[ackv1alpha1.AnnotationAdoptionPolicy] = "adopt"
			}
			var calls []elbCall
			if !tc.managed {
				call := describe("healthy", "")
				call.groupARN = "replacement"
				calls = append(calls, call)
				if tc.requestAdoption {
					calls = append(calls, call)
				}
			}
			rm := mockELB(t, calls...)
			rm.cfg.FeatureGates = featuregate.GetDefaultFeatureGates()
			latest, err := rm.ReadOne(t.Context(), r)
			if tc.requestAdoption {
				var retry *ackrequeue.RequeueNeeded
				require.ErrorAs(t, err, &retry)
				require.Nil(t, latest.(*resource).ko.Status.Registration)
				latest, err = rm.ReadOne(t.Context(), latest)
			}
			if tc.managed {
				require.ErrorIs(t, err, ackerr.Terminal)
				require.Equal(t, testGroupARN, *latest.(*resource).ko.Status.Registration.TargetGroupARN)
			} else {
				require.NoError(t, err)
				require.Equal(t, "replacement", *latest.(*resource).ko.Status.Registration.TargetGroupARN)
			}
		})
	}
}

func boundDeletion(t *testing.T) *resource {
	t.Helper()
	r := attachment()
	(&resourceDescriptor{}).MarkManaged(r)
	bound, err := r.registration()
	require.NoError(t, err)
	r.ko.Status.Registration = bound
	r.ko.Spec = svcapitypes.TargetGroupAttachmentSpec{}
	now := metav1.Now()
	r.ko.DeletionTimestamp = &now
	return r
}

func TestDeleteAlreadyDrainingRegistration(t *testing.T) {
	draining := describe("draining", "Target.DeregistrationInProgress")
	rm := mockELB(t, draining, elbCall{action: "DeregisterTargets"}, draining, describe("unused", "Target.NotRegistered"))
	ctx := t.Context()
	r := boundDeletion(t)
	observed, err := rm.ReadOne(ctx, r)
	require.NoError(t, err, "a preexisting drain must reach Delete")
	latest, err := rm.Delete(ctx, observed)
	var retry *ackrequeue.RequeueNeededAfter
	require.ErrorAs(t, err, &retry)
	require.True(t, aws.ToBool(latest.(*resource).ko.Status.DeregistrationRequested))
	require.Nil(t, r.ko.Status.DeregistrationRequested)
	_, err = rm.ReadOne(ctx, latest)
	require.ErrorAs(t, err, &retry, "wait without a second DeregisterTargets")
	_, err = rm.ReadOne(ctx, latest)
	require.ErrorIs(t, err, ackerr.NotFound)
}

func TestTargetHealthErrors(t *testing.T) {
	for _, code := range []string{"TargetGroupNotFound", "InvalidTarget", "AccessDenied"} {
		t.Run(code, func(t *testing.T) {
			call := elbCall{action: "DescribeTargetHealth", errorCode: code}
			rm := mockELB(t, call, call)
			_, err := rm.ReadOne(t.Context(), attachment())
			require.ErrorContains(t, err, code)
			require.NotErrorIs(t, err, ackerr.NotFound)
			_, err = rm.ReadOne(t.Context(), boundDeletion(t))
			if code == "AccessDenied" {
				require.ErrorContains(t, err, code)
				require.NotErrorIs(t, err, ackerr.NotFound)
			} else {
				require.ErrorIs(t, err, ackerr.NotFound)
			}
		})
	}
}

func TestDeregisterErrors(t *testing.T) {
	t.Run("group gone", func(t *testing.T) {
		rm := mockELB(t, elbCall{action: "DeregisterTargets", errorCode: "TargetGroupNotFound"})
		_, err := rm.Delete(t.Context(), boundDeletion(t))
		require.NoError(t, err)
	})
	t.Run("invalid target confirmed by read", func(t *testing.T) {
		rm := mockELB(t, elbCall{action: "DeregisterTargets", errorCode: "InvalidTarget"},
			elbCall{action: "DescribeTargetHealth", errorCode: "InvalidTarget"})
		latest, err := rm.Delete(t.Context(), boundDeletion(t))
		var retry *ackrequeue.RequeueNeededAfter
		require.ErrorAs(t, err, &retry)
		require.Nil(t, latest.(*resource).ko.Status.DeregistrationRequested)
		_, err = rm.ReadOne(t.Context(), latest)
		require.ErrorIs(t, err, ackerr.NotFound)
	})
	t.Run("access denied", func(t *testing.T) {
		rm := mockELB(t, elbCall{action: "DeregisterTargets", errorCode: "AccessDenied"})
		latest, err := rm.Delete(t.Context(), boundDeletion(t))
		require.ErrorContains(t, err, "AccessDenied")
		require.Nil(t, latest.(*resource).ko.Status.DeregistrationRequested)
	})
}

func reference(name string) *ackv1alpha1.AWSResourceReferenceWrapper {
	return &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String(name)}}
}

func TestUnresolvedTargetGroup(t *testing.T) {
	r := attachment()
	r.ko.Spec.TargetGroupARN = nil
	r.ko.Spec.TargetGroupRef = reference("parent")
	rm := mockELB(t)
	_, err := rm.ReadOne(t.Context(), r)
	var retry *ackrequeue.RequeueNeededAfter
	require.ErrorAs(t, err, &retry)
	require.ErrorContains(t, err, "parent")
	r.ko.Spec.Target.ID = nil
	_, err = rm.ReadOne(t.Context(), r)
	require.ErrorIs(t, err, ackerr.Terminal)
}

func TestAdoptionFieldsPreserveReference(t *testing.T) {
	r := attachment()
	r.ko.Spec.TargetGroupRef = reference("parent")
	r.ko.Spec.TargetGroupARN = nil
	fields := map[string]string{"targetGroupARN": testGroupARN}
	require.NoError(t, r.PopulateResourceFromAnnotation(fields))
	require.Nil(t, r.ko.Spec.TargetGroupARN)

	r.ko.Spec.TargetGroupARN = aws.String(testGroupARN)
	require.NoError(t, r.PopulateResourceFromAnnotation(fields))
	fields["targetGroupARN"] = "other-group"
	require.ErrorContains(t, r.PopulateResourceFromAnnotation(fields), "other-group")
	require.Equal(t, testGroupARN, *r.ko.Spec.TargetGroupARN)
}

func TestAdoptionFieldsWithDirectARN(t *testing.T) {
	fields := map[string]string{"targetGroupARN": testGroupARN}
	r := attachment()
	require.NoError(t, r.PopulateResourceFromAnnotation(fields))
	fields["targetGroupARN"] = "other-group"
	require.ErrorContains(t, r.PopulateResourceFromAnnotation(fields), "other-group")
	require.Equal(t, testGroupARN, *r.ko.Spec.TargetGroupARN)

	r.ko.Spec.TargetGroupARN = nil
	require.NoError(t, r.PopulateResourceFromAnnotation(fields))
	require.Equal(t, "other-group", *r.ko.Spec.TargetGroupARN)
}

func TestResolveAdoptionAfterInterruptedSpecPatch(t *testing.T) {
	r := attachment()
	r.ko.Status.Registration, _ = r.registration()
	r.ko.Spec.TargetGroupARN = nil
	// An annotation may change after adoption. Only the saved ARN is trusted.
	r.ko.Annotations = map[string]string{
		ackv1alpha1.AnnotationAdopted:        "true",
		ackv1alpha1.AnnotationAdoptionFields: `{"targetGroupARN":"untrusted"}`,
	}
	rm := mockELB(t)
	_, _, err := rm.ResolveReferences(t.Context(), nil, r)
	require.Error(t, err, "an observation without the finalizer cannot supply a missing ARN")
	(&resourceDescriptor{}).MarkManaged(r)
	resolved, hasRef, err := rm.ResolveReferences(t.Context(), nil, r)
	require.NoError(t, err)
	require.False(t, hasRef)
	require.Equal(t, testGroupARN, *resolved.(*resource).ko.Spec.TargetGroupARN)
	require.Nil(t, r.ko.Spec.TargetGroupARN)
}

func TestTargetGroupReferenceOwnership(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, svcapitypes.AddToScheme(scheme))
	for _, tc := range []struct {
		name, ignored                                                      string
		driftGate, readOnlyGate, childRO, parentRO, deleting, wantResolved bool
		strictAdopt                                                        bool
	}{
		{name: "gate disabled", ignored: "spec.targets"},
		{name: "annotation missing", driftGate: true},
		{name: "different field", driftGate: true, ignored: "spec.targets.id"},
		{name: "shared group", driftGate: true, ignored: "spec.healthCheckPath, spec.targets ", wantResolved: true},
		{name: "entire spec ignored", driftGate: true, ignored: "spec", wantResolved: true},
		{name: "read-only child", readOnlyGate: true, childRO: true, wantResolved: true},
		{name: "strict adoption takes ownership even on read-only child", readOnlyGate: true, childRO: true, strictAdopt: true},
		{name: "read-only parent", readOnlyGate: true, parentRO: true, wantResolved: true},
		{name: "disabled read-only gate", childRO: true, parentRO: true},
		{name: "deleting", deleting: true, wantResolved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rm := mockELB(t)
			rm.cfg.FeatureGates, _ = featuregate.GetFeatureGatesWithOverrides(map[string]bool{
				featuregate.IgnoreFieldDrift: tc.driftGate, featuregate.ReadOnlyResources: tc.readOnlyGate,
			})
			r := attachment()
			r.ko.Namespace = "default"
			r.ko.Spec.TargetGroupARN = nil
			r.ko.Spec.TargetGroupRef = reference("parent")
			if tc.childRO {
				r.ko.Annotations = map[string]string{ackv1alpha1.AnnotationReadOnly: "true"}
			}
			if tc.strictAdopt {
				r.ko.Annotations[ackv1alpha1.AnnotationAdoptionPolicy] = "adopt"
			}
			if tc.deleting {
				now := metav1.Now()
				r.ko.DeletionTimestamp = &now
			}
			parent := &svcapitypes.TargetGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "parent", Namespace: r.ko.Namespace,
					Annotations: map[string]string{ackv1alpha1.AnnotationIgnoreFieldDrift: tc.ignored}},
				Status: svcapitypes.TargetGroupStatus{
					Conditions:          []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: corev1.ConditionTrue}},
					ACKResourceMetadata: &ackv1alpha1.ResourceMetadata{ARN: (*ackv1alpha1.AWSResourceName)(aws.String(testGroupARN))},
				},
			}
			if tc.parentRO {
				parent.Annotations[ackv1alpha1.AnnotationReadOnly] = "true"
			}
			reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(parent).Build()
			resolved, hasRef, err := rm.ResolveReferences(t.Context(), reader, r)
			require.True(t, hasRef)
			if tc.wantResolved {
				require.NoError(t, err)
				require.Equal(t, testGroupARN, aws.ToString(resolved.(*resource).ko.Spec.TargetGroupARN))
			} else {
				var retry *ackrequeue.RequeueNeededAfter
				require.ErrorAs(t, err, &retry)
				require.ErrorContains(t, err, "default/parent")
				require.Nil(t, resolved.(*resource).ko.Spec.TargetGroupARN)
			}
		})
	}
}
