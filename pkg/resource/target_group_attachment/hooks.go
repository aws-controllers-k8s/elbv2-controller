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
	"time"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
)

// registration resolves the identity to use for an AWS operation. On deletion,
// the stored identity survives edits to the spec or loss of the parent reference.
func (r *resource) registration() (*svcapitypes.TargetGroupRegistration, error) {
	ko := r.ko
	bound := ko.Status.Registration
	if !ko.DeletionTimestamp.IsZero() && bound != nil {
		return bound, nil
	}
	target := ko.Spec.Target
	if ko.Spec.TargetGroupARN == nil || target == nil || aws.ToString(target.ID) == "" {
		return nil, ackerr.NewTerminalError(fmt.Errorf("spec.target.id and a target group ARN or reference are required"))
	}
	if port := target.Port; port != nil && (*port < 1 || *port > 65535) {
		return nil, ackerr.NewTerminalError(fmt.Errorf("spec.target.port must be between 1 and 65535"))
	}
	desired := &svcapitypes.TargetGroupRegistration{
		TargetGroupARN:   ko.Spec.TargetGroupARN,
		ID:               target.ID,
		Port:             target.Port,
		AvailabilityZone: target.AvailabilityZone,
	}
	if bound != nil && !reflect.DeepEqual(desired, bound) {
		return nil, ackerr.NewTerminalError(fmt.Errorf("create a new attachment to change the target or the resolved target group"))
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
	deleting := !r.ko.DeletionTimestamp.IsZero()
	if deleting && r.ko.Status.Registration == nil {
		// No RegisterTargets call can have been made before the identity was saved.
		return nil, ackerr.NotFound
	}
	registration, err := r.registration()
	if err != nil {
		return nil, err
	}
	out, err := rm.sdkapi.DescribeTargetHealth(ctx, &svcsdk.DescribeTargetHealthInput{
		TargetGroupArn: registration.TargetGroupARN,
		Targets:        sdkTargets(registration),
	})
	rm.metrics.RecordAPICall("READ_ONE", "DescribeTargetHealth", err)
	if err != nil {
		var groupGone *svcsdktypes.TargetGroupNotFoundException
		if deleting && errors.As(err, &groupGone) {
			return nil, ackerr.NotFound
		}
		return nil, err
	}
	if err := registrationState(out.TargetHealthDescriptions); err != nil {
		return nil, err
	}
	ko := r.ko.DeepCopy()
	// An explicitly adopted registration is first observed through ReadOne.
	ko.Status.Registration = registration.DeepCopy()
	rm.setStatusDefaults(ko)
	return &resource{ko}, nil
}

// registrationState distinguishes membership from the target's ability to serve traffic.
func registrationState(descriptions []svcsdktypes.TargetHealthDescription) error {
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
	if health.State == svcsdktypes.TargetHealthStateEnumDraining || health.Reason == svcsdktypes.TargetHealthReasonEnumDeregistrationInProgress {
		return waitForDeregistration()
	}
	return nil
}

func waitForDeregistration() error {
	return ackrequeue.NeededAfter(fmt.Errorf("waiting for target deregistration"), 5*time.Second)
}
