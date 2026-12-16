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
	"reflect"
	"strings"
	"time"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	"github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Check the same TargetGroup object that the generated resolver uses for its
// ARN, including when the reference crosses namespaces.
func (rm *resourceManager) targetGroupReader(reader client.Reader, res acktypes.AWSResource) client.Reader {
	gates := rm.cfg.FeatureGates
	if res.IsBeingDeleted() {
		return reader
	}
	if gates.IsEnabled(featuregate.ReadOnlyResources) && ackrt.IsReadOnly(res) {
		// ACK handles strict adoption before read-only observation. That path
		// adds a finalizer and must pass the same ownership check as a writer.
		policy, _ := ackrt.GetAdoptionPolicy(res)
		if policy != ackrt.AdoptionPolicy_Adopt || !gates.IsEnabled(featuregate.ResourceAdoption) ||
			ackrt.IsAdopted(res) || (&resourceDescriptor{}).IsManaged(res) {
			return reader
		}
	}
	return &sharedTargetGroupReader{reader, gates}
}

type sharedTargetGroupReader struct {
	client.Reader
	gates featuregate.FeatureGates
}

func (r *sharedTargetGroupReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	parent, ok := obj.(*svcapitypes.TargetGroup)
	if !ok {
		return nil
	}
	if r.gates.IsEnabled(featuregate.ReadOnlyResources) && strings.EqualFold(parent.Annotations[ackv1alpha1.AnnotationReadOnly], "true") {
		return nil
	}
	if r.gates.IsEnabled(featuregate.IgnoreFieldDrift) {
		for _, path := range strings.Split(parent.Annotations[ackv1alpha1.AnnotationIgnoreFieldDrift], ",") {
			switch strings.TrimSpace(path) {
			case "spec", "spec.targets":
				return nil
			}
		}
	}
	err := fmt.Errorf("TargetGroup %s manages its targets. Enable IgnoreFieldDrift and set its %s annotation to spec.targets", key, ackv1alpha1.AnnotationIgnoreFieldDrift)
	return ackrequeue.NeededAfter(err, ackrequeue.DefaultRequeueAfterDuration)
}

// ACK merge-patches status and adoption metadata by namespace and name.
// A replacement CR can receive all or just the changed fields of an old binding.
func validBinding(ko *svcapitypes.TargetGroupAttachment) bool {
	bound := ko.Status.Registration
	return bound != nil && aws.ToString(bound.AttachmentUID) == string(ko.UID) &&
		ko.UID != "" && aws.ToString(bound.ID) != "" && aws.ToString(bound.TargetGroupARN) != "" &&
		(bound.Port == nil || (*bound.Port >= 1 && *bound.Port <= 65535))
}

// registration resolves the identity to use for an AWS operation. On deletion,
// the stored identity survives edits to the spec or loss of the parent reference.
func (r *resource) registration() (*svcapitypes.TargetGroupRegistration, error) {
	ko := r.ko
	bound := ko.Status.Registration
	if r.IsBeingDeleted() {
		if !validBinding(ko) {
			return nil, ackerr.NotFound
		}
		return bound, nil
	}
	if bound != nil && !validBinding(ko) {
		return nil, ackerr.NewTerminalError(fmt.Errorf("saved registration is incomplete or belongs to a different attachment (saved UID %q, current UID %q). Delete and recreate this attachment and explicitly adopt any existing target it should manage", aws.ToString(bound.AttachmentUID), ko.UID))
	}
	target := ko.Spec.Target
	if target == nil || aws.ToString(target.ID) == "" {
		return nil, ackerr.NewTerminalError(fmt.Errorf("spec.target.id is required"))
	}
	if port := target.Port; port != nil && (*port < 1 || *port > 65535) {
		return nil, ackerr.NewTerminalError(fmt.Errorf("spec.target.port must be between 1 and 65535"))
	}
	if aws.ToString(ko.Spec.TargetGroupARN) == "" {
		if ref := ko.Spec.TargetGroupRef; ref != nil && ref.From != nil && aws.ToString(ref.From.Name) != "" {
			// Read-only reconciliation can reach ReadOne before the reference resolves.
			return nil, ackrequeue.NeededAfter(fmt.Errorf("waiting for TargetGroup reference %q to resolve", *ref.From.Name), ackrequeue.DefaultRequeueAfterDuration)
		}
		return nil, ackerr.NewTerminalError(fmt.Errorf("spec.targetGroupARN or a named spec.targetGroupRef is required"))
	}
	desired := &svcapitypes.TargetGroupRegistration{
		AttachmentUID:    aws.String(string(ko.UID)),
		TargetGroupARN:   ko.Spec.TargetGroupARN,
		ID:               target.ID,
		Port:             target.Port,
		AvailabilityZone: target.AvailabilityZone,
	}
	if bound != nil && (&resourceDescriptor{}).IsManaged(r) {
		previous := *bound
		previous.TargetGroupARN = desired.TargetGroupARN
		if !reflect.DeepEqual(&previous, desired) {
			return nil, ackerr.NewTerminalError(fmt.Errorf("create a new attachment to change the bound target"))
		}
		if ko.Spec.TargetGroupRef == nil && aws.ToString(bound.TargetGroupARN) != *desired.TargetGroupARN {
			return nil, ackerr.NewTerminalError(fmt.Errorf(
				"attachment is bound to target group %q but now resolves to %q. Create a new attachment for the replacement group",
				aws.ToString(bound.TargetGroupARN), *desired.TargetGroupARN))
		}
	}
	return desired, nil
}

// sdkTargets builds the singleton list shared by all three ELB operations.
// Leave optional fields unset so ELB uses the same defaults on every request.
func sdkTargets(target *svcapitypes.TargetGroupRegistration) []svcsdktypes.TargetDescription {
	entry := svcsdktypes.TargetDescription{Id: target.ID, AvailabilityZone: target.AvailabilityZone}
	if target.Port != nil {
		entry.Port = aws.Int32(int32(*target.Port))
	}
	return []svcsdktypes.TargetDescription{entry}
}

// findRegistration reads only the selected target. ELB also returns a health
// description for a target that has never been registered.
func (rm *resourceManager) findRegistration(ctx context.Context, r *resource) (*resource, error) {
	deleting := r.IsBeingDeleted()
	managed := (&resourceDescriptor{}).IsManaged(r)
	if !deleting && !managed && r.ko.Status.Registration != nil && !validBinding(r.ko) {
		return r.clearObservedRegistration()
	}
	registration, err := r.registration()
	if err != nil {
		return nil, err
	}
	bound := r.ko.Status.Registration
	// A read-only or unmanaged read can populate status without acquiring
	// ownership. Only a managed attachment has an old registration to release.
	if !deleting && managed && bound != nil && aws.ToString(bound.TargetGroupARN) != *registration.TargetGroupARN {
		readOnly := rm.cfg.FeatureGates.IsEnabled(featuregate.ReadOnlyResources) && ackrt.IsReadOnly(r)
		if readOnly || ackrt.IsAdopted(r) {
			return nil, ackerr.NewTerminalError(fmt.Errorf("attachment is bound to %q and its reference now selects %q. Create a new attachment to observe or adopt the replacement", aws.ToString(bound.TargetGroupARN), *registration.TargetGroupARN))
		}
		return rm.prepareReplacement(ctx, r, bound, registration)
	}
	// A terminated instance can already report draining before this controller
	// has requested deregistration. Let Delete issue the first request.
	waitWhileDraining := !deleting || aws.ToBool(r.ko.Status.DeregistrationRequested)
	if err := rm.readTargetHealth(ctx, registration, waitWhileDraining); err != nil {
		// NotFound sends ACK straight to Create, which adds a finalizer before
		// calling our create hook. Clear any unowned observation in a separate
		// reconcile so a deletion or failed status patch cannot claim that target.
		if !deleting && !managed && bound != nil && errors.Is(err, ackerr.NotFound) {
			return r.clearObservedRegistration()
		}
		if deleting && registrationGone(err) {
			return nil, ackerr.NotFound
		}
		return nil, err
	}
	observing := rm.cfg.FeatureGates.IsEnabled(featuregate.ReadOnlyResources) && ackrt.IsReadOnly(r)
	adopting := rm.cfg.FeatureGates.IsEnabled(featuregate.ResourceAdoption) && ackrt.NeedAdoption(r)
	if !deleting && !managed && adopting && bound != nil && !reflect.DeepEqual(bound, registration) {
		// Start adoption with a clean patch base. ACK otherwise merge-patches
		// just the changed selector fields if the object is replaced mid-adoption.
		policy, _ := ackrt.GetAdoptionPolicy(r)
		if !observing || policy == ackrt.AdoptionPolicy_Adopt {
			return r.clearObservedRegistration()
		}
	}
	if !deleting && managed && bound == nil {
		// We have not attempted a write for this identity. Another owner
		// may have registered it between the reference change and this read.
		return nil, ackrequeue.NeededAfter(fmt.Errorf("target %q is already registered in %q before this attachment could register it", *registration.ID, *registration.TargetGroupARN), ackrequeue.DefaultRequeueAfterDuration)
	}
	ko := r.ko.DeepCopy()
	// Adoption needs the identity in status before ACK adds its finalizer.
	// Ordinary reads of someone else's registration may only report conditions.
	if managed || adopting || observing {
		ko.Status.Registration = registration.DeepCopy()
	} else {
		ko.Status.Registration = nil
	}
	rm.setStatusDefaults(ko)
	return &resource{ko}, nil
}

func (r *resource) clearObservedRegistration() (*resource, error) {
	ko := r.ko.DeepCopy()
	ko.Status.Registration = nil
	return &resource{ko}, ackrequeue.Needed(fmt.Errorf("clearing previously observed registration before taking ownership"))
}

func (rm *resourceManager) readTargetHealth(ctx context.Context, registration *svcapitypes.TargetGroupRegistration, waitWhileDraining bool) error {
	out, err := rm.sdkapi.DescribeTargetHealth(ctx, &svcsdk.DescribeTargetHealthInput{
		TargetGroupArn: registration.TargetGroupARN,
		Targets:        sdkTargets(registration),
	})
	rm.metrics.RecordAPICall("READ_ONE", "DescribeTargetHealth", err)
	if err != nil {
		return err
	}
	return registrationState(out.TargetHealthDescriptions, waitWhileDraining)
}

// Relinquish the old identity only after observing it gone and the replacement
// slot empty. The next reconcile repeats the normal read and two-step create.
func (rm *resourceManager) prepareReplacement(ctx context.Context, r *resource, old, next *svcapitypes.TargetGroupRegistration) (*resource, error) {
	err := rm.readTargetHealth(ctx, old, false)
	var groupGone *svcsdktypes.TargetGroupNotFoundException
	if err == nil {
		return nil, ackrequeue.NeededAfter(fmt.Errorf("target %q is still registered in %q while its reference selects %q. Restore the original reference to keep it, or create a second attachment for the new group, wait for target health, then delete this attachment", *old.ID, *old.TargetGroupARN, *next.TargetGroupARN), ackrequeue.DefaultRequeueAfterDuration)
	}
	if !errors.Is(err, ackerr.NotFound) && !errors.As(err, &groupGone) {
		return nil, err
	}
	err = rm.readTargetHealth(ctx, next, false)
	if err == nil {
		return nil, ackrequeue.NeededAfter(fmt.Errorf("target %q from %q is already registered in replacement group %q", *next.ID, *old.TargetGroupARN, *next.TargetGroupARN), ackrequeue.DefaultRequeueAfterDuration)
	}
	if !errors.Is(err, ackerr.NotFound) {
		return nil, err
	}
	ko := r.ko.DeepCopy()
	ko.Status.Registration = nil
	return &resource{ko}, ackrequeue.Needed(fmt.Errorf("previous registration in %q is gone, preparing to register in %q", *old.TargetGroupARN, *next.TargetGroupARN))
}

// registrationState distinguishes membership from the target's ability to serve traffic.
func registrationState(descriptions []svcsdktypes.TargetHealthDescription, waitWhileDraining bool) error {
	if len(descriptions) == 0 {
		return ackerr.NotFound
	}
	if len(descriptions) != 1 || descriptions[0].TargetHealth == nil {
		return fmt.Errorf("expected a single target health result for the requested registration")
	}
	health := descriptions[0].TargetHealth
	if health.Reason == svcsdktypes.TargetHealthReasonEnumNotRegistered {
		return ackerr.NotFound
	}
	draining := health.State == svcsdktypes.TargetHealthStateEnumDraining || health.Reason == svcsdktypes.TargetHealthReasonEnumDeregistrationInProgress
	if draining && waitWhileDraining {
		return waitForDeregistration()
	}
	return nil
}

func registrationGone(err error) bool {
	var groupGone *svcsdktypes.TargetGroupNotFoundException
	var targetGone *svcsdktypes.InvalidTargetException
	return errors.As(err, &groupGone) || errors.As(err, &targetGone)
}

func waitForDeregistration() error {
	return ackrequeue.NeededAfter(fmt.Errorf("waiting for target deregistration"), 5*time.Second)
}
