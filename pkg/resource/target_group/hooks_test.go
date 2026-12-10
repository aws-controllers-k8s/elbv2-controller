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

package target_group

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	"k8s.io/apimachinery/pkg/runtime"
)

func ptr(s string) *string {
	return &s
}

func TestTargetManagementPolicy(t *testing.T) {
	live := []*svcapitypes.TargetDescription{{ID: ptr("10.0.0.10")}}
	skip := ptr("SkipTargetsIfUnset")
	for _, tc := range []struct {
		name    string
		policy  *string
		targets []*svcapitypes.TargetDescription
		drift   bool
	}{
		{"legacy omitted", nil, nil, true},
		{"opted in omitted", skip, nil, false},
		{"opted in empty", skip, []*svcapitypes.TargetDescription{}, true},
		{"opted in same", skip, live, false},
		{"opted in replacement", skip, []*svcapitypes.TargetDescription{{ID: ptr("10.0.0.11")}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := svcapitypes.TargetGroupSpec{TargetManagementPolicy: tc.policy, Targets: tc.targets}
			wire, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			var stored svcapitypes.TargetGroupSpec
			if err := json.Unmarshal(wire, &stored); err != nil {
				t.Fatal(err)
			}
			if (stored.Targets == nil) != (tc.targets == nil) {
				t.Fatalf("JSON round trip changed target presence: %s", wire)
			}
			obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
			if err != nil {
				t.Fatal(err)
			}
			if _, present := obj["targets"]; present != (tc.targets != nil) {
				t.Fatalf("target presence changed in unstructured object: %v", obj)
			}
			desired := &resource{&svcapitypes.TargetGroup{Spec: stored}}
			latest := desired.DeepCopy().(*resource)
			latest.ko.Spec.Targets = live
			delta := newResourceDelta(desired, latest)
			if got := delta.DifferentAt("Spec.Targets"); got != tc.drift {
				t.Fatalf("target drift = %t, want %t", got, tc.drift)
			}
		})
	}
}

func TestDescribeTargetsPreservesOmission(t *testing.T) {
	obj := &resource{&svcapitypes.TargetGroup{Spec: svcapitypes.TargetGroupSpec{
		TargetManagementPolicy: ptr("SkipTargetsIfUnset"),
	}}}
	// A delegated read has no dependency on the target-health API or group ARN.
	var rm resourceManager
	if err := rm.describeTargets(context.Background(), obj); err != nil || obj.ko.Spec.Targets != nil {
		t.Fatalf("delegated read returned targets %v, error %v", obj.ko.Spec.Targets, err)
	}
}

func TestInlineRegistrationIdentity(t *testing.T) {
	groupPort, otherPort := int64(8080), int64(8081)
	ip, zoneA, zoneB := "10.0.0.1", "us-west-2a", "us-west-2b"
	liveDefault := &svcapitypes.TargetDescription{ID: &ip, Port: &groupPort, AvailabilityZone: &zoneA}
	liveOther := &svcapitypes.TargetDescription{ID: &ip, Port: &otherPort, AvailabilityZone: &zoneA}
	inferred := &svcapitypes.TargetDescription{ID: &ip}
	explicitZone := &svcapitypes.TargetDescription{ID: &ip, Port: &groupPort, AvailabilityZone: &zoneB}
	skip := ptr("SkipTargetsIfUnset")
	type targets = []*svcapitypes.TargetDescription
	for _, tc := range []struct {
		name                  string
		live, want, add, drop targets
	}{
		{"default port and inferred zone", targets{liveDefault}, targets{inferred}, nil, nil},
		{"drop only the extra port", targets{liveDefault, liveOther}, targets{inferred}, nil, targets{liveOther}},
		{"replace port on the same IP", targets{liveOther}, targets{inferred}, targets{inferred}, targets{liveOther}},
		{"explicit zone participates in identity", targets{liveDefault}, targets{explicitZone}, targets{explicitZone}, targets{liveDefault}},
		{"same IP on two ports", targets{liveDefault, liveOther}, targets{liveOther, inferred}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := &svcapitypes.TargetGroupSpec{Targets: tc.live, Port: &groupPort}
			want := &svcapitypes.TargetGroupSpec{Targets: tc.want, TargetManagementPolicy: skip}
			add, drop := getTargetsDifference(live, want)
			if !reflect.DeepEqual(add, tc.add) || !reflect.DeepEqual(drop, tc.drop) {
				t.Fatalf("unexpected changes: added %v, removed %v", add, drop)
			}
			if inferred.Port != nil || inferred.AvailabilityZone != nil {
				t.Fatal("comparison wrote resolved values back into the user spec")
			}
		})
	}
}

func TestContainsExactTargetGroupAttribute(t *testing.T) {
	attributes := []*svcapitypes.TargetGroupAttribute{
		{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
		{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("60")},
		{Key: ptr("stickiness.enabled"), Value: nil},
	}

	tests := []struct {
		name     string
		target   *svcapitypes.TargetGroupAttribute
		expected bool
	}{
		{
			name:     "matching key and value",
			target:   &svcapitypes.TargetGroupAttribute{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			expected: true,
		},
		{
			name:     "matching key but different value",
			target:   &svcapitypes.TargetGroupAttribute{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("false")},
			expected: false,
		},
		{
			name:     "key not found",
			target:   &svcapitypes.TargetGroupAttribute{Key: ptr("slow_start.duration_seconds"), Value: ptr("30")},
			expected: false,
		},
		{
			name:     "nil key in target",
			target:   &svcapitypes.TargetGroupAttribute{Key: nil, Value: ptr("true")},
			expected: false,
		},
		{
			name:     "nil value in target (base has non-nil value)",
			target:   &svcapitypes.TargetGroupAttribute{Key: ptr("proxy_protocol_v2.enabled"), Value: nil},
			expected: false,
		},
		{
			name:     "both values nil with matching key",
			target:   &svcapitypes.TargetGroupAttribute{Key: ptr("stickiness.enabled"), Value: nil},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := containsExactTargetGroupAttribute(attributes, tt.target)
			if result != tt.expected {
				t.Errorf("containsExactTargetGroupAttribute() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestTargetGroupAttributesHaveDrifted(t *testing.T) {
	tests := []struct {
		name    string
		desired []*svcapitypes.TargetGroupAttribute
		latest  []*svcapitypes.TargetGroupAttribute
		drifted bool
	}{
		{
			name: "no drift - identical attributes",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			},
			drifted: false,
		},
		{
			name:    "no drift - both empty",
			desired: []*svcapitypes.TargetGroupAttribute{},
			latest:  []*svcapitypes.TargetGroupAttribute{},
			drifted: false,
		},
		{
			name: "drift - attribute value modified",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("false")},
			},
			drifted: true,
		},
		{
			name: "drift - desired attribute missing from latest",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
				{Key: ptr("slow_start.duration_seconds"), Value: ptr("30")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			},
			drifted: true,
		},
		{
			name: "no drift - latest has extra undeclared attributes",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
				{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("300")},
				{Key: ptr("slow_start.duration_seconds"), Value: ptr("0")},
			},
			drifted: false,
		},
		{
			name:    "no drift - empty desired leaves AWS state untouched",
			desired: []*svcapitypes.TargetGroupAttribute{},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			},
			drifted: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := targetGroupAttributesHaveDrifted(tt.desired, tt.latest)
			if result != tt.drifted {
				t.Errorf("targetGroupAttributesHaveDrifted() = %v, want %v", result, tt.drifted)
			}
		})
	}
}

func TestCompareTargetGroupAttributes(t *testing.T) {
	tests := []struct {
		name       string
		desired    []*svcapitypes.TargetGroupAttribute
		latest     []*svcapitypes.TargetGroupAttribute
		expectDiff bool
	}{
		{
			name: "no diff - identical",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val1")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val1")},
			},
			expectDiff: false,
		},
		{
			name: "diff - value changed",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val2")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val1")},
			},
			expectDiff: true,
		},
		{
			name:    "no diff - empty desired attributes",
			desired: []*svcapitypes.TargetGroupAttribute{},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val1")},
			},
			expectDiff: false,
		},
		{
			name: "no diff - latest has extra undeclared attribute",
			desired: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val1")},
			},
			latest: []*svcapitypes.TargetGroupAttribute{
				{Key: ptr("key1"), Value: ptr("val1")},
				{Key: ptr("key2"), Value: ptr("val2")},
			},
			expectDiff: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delta := ackcompare.NewDelta()
			a := &resource{ko: &svcapitypes.TargetGroup{
				Spec: svcapitypes.TargetGroupSpec{
					Attributes: tt.desired,
				},
			}}
			b := &resource{ko: &svcapitypes.TargetGroup{
				Spec: svcapitypes.TargetGroupSpec{
					Attributes: tt.latest,
				},
			}}
			compareTargetGroupAttributes(delta, a, b)
			hasDiff := len(delta.Differences) > 0
			if hasDiff != tt.expectDiff {
				t.Errorf("compareTargetGroupAttributes() produced diff=%v, want diff=%v", hasDiff, tt.expectDiff)
			}
		})
	}
}

func TestDeregistrationDelayTimeoutScenario(t *testing.T) {
	t.Run("step1_initial_no_timeout_set", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("300")},
		}

		if targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected no drift: user has no desired attributes, AWS defaults should be preserved")
		}

		delta := ackcompare.NewDelta()
		a := &resource{ko: &svcapitypes.TargetGroup{Spec: svcapitypes.TargetGroupSpec{Attributes: desired}}}
		b := &resource{ko: &svcapitypes.TargetGroup{Spec: svcapitypes.TargetGroupSpec{Attributes: latest}}}
		compareTargetGroupAttributes(delta, a, b)
		if len(delta.Differences) != 0 {
			t.Error("expected no delta when desired attributes is empty")
		}
	})

	t.Run("step2_set_timeout_to_60", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("60")},
		}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("300")},
		}

		if !targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected drift: desired=60, latest=300")
		}
	})

	t.Run("step3_modify_timeout_to_120", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("120")},
		}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("60")},
		}

		if !targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected drift: desired=120, latest=60")
		}
	})

	t.Run("step4_remove_attribute_leaves_aws_untouched", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("120")},
		}

		if targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected no drift: removing an attribute from spec leaves the AWS value untouched")
		}
	})
}

func TestMultiAttributeDriftScenario(t *testing.T) {
	t.Run("step1_set_multiple_attributes", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("60")},
			{Key: ptr("preserve_client_ip.enabled"), Value: ptr("true")},
			{Key: ptr("load_balancing.algorithm.type"), Value: ptr("least_outstanding_requests")},
			{Key: ptr("slow_start.duration_seconds"), Value: ptr("30")},
		}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("false")},
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("300")},
			{Key: ptr("preserve_client_ip.enabled"), Value: ptr("false")},
			{Key: ptr("load_balancing.algorithm.type"), Value: ptr("round_robin")},
			{Key: ptr("slow_start.duration_seconds"), Value: ptr("0")},
		}

		if !targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected drift: all 5 attributes differ from AWS defaults")
		}

		delta := ackcompare.NewDelta()
		a := &resource{ko: &svcapitypes.TargetGroup{Spec: svcapitypes.TargetGroupSpec{Attributes: desired}}}
		b := &resource{ko: &svcapitypes.TargetGroup{Spec: svcapitypes.TargetGroupSpec{Attributes: latest}}}
		compareTargetGroupAttributes(delta, a, b)
		if len(delta.Differences) == 0 {
			t.Error("expected delta differences for 5 attribute changes")
		}
	})

	t.Run("step2_modify_subset_of_attributes", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("120")},
			{Key: ptr("preserve_client_ip.enabled"), Value: ptr("true")},
			{Key: ptr("load_balancing.algorithm.type"), Value: ptr("least_outstanding_requests")},
			{Key: ptr("slow_start.duration_seconds"), Value: ptr("60")},
		}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("60")},
			{Key: ptr("preserve_client_ip.enabled"), Value: ptr("true")},
			{Key: ptr("load_balancing.algorithm.type"), Value: ptr("least_outstanding_requests")},
			{Key: ptr("slow_start.duration_seconds"), Value: ptr("30")},
		}

		if !targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected drift: 2 attributes modified (timeout 60->120, slow_start 30->60)")
		}
	})

	t.Run("step3_remove_some_attributes_leaves_aws_untouched", func(t *testing.T) {
		desired := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("120")},
			{Key: ptr("slow_start.duration_seconds"), Value: ptr("60")},
		}
		latest := []*svcapitypes.TargetGroupAttribute{
			{Key: ptr("proxy_protocol_v2.enabled"), Value: ptr("true")},
			{Key: ptr("deregistration_delay.timeout_seconds"), Value: ptr("120")},
			{Key: ptr("preserve_client_ip.enabled"), Value: ptr("true")},
			{Key: ptr("load_balancing.algorithm.type"), Value: ptr("least_outstanding_requests")},
			{Key: ptr("slow_start.duration_seconds"), Value: ptr("60")},
		}

		if targetGroupAttributesHaveDrifted(desired, latest) {
			t.Error("expected no drift: all declared attributes match; undeclared attributes are left untouched")
		}
	})
}
