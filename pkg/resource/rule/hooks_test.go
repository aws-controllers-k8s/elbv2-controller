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

package rule

import (
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/stretchr/testify/assert"

	svcapitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
)

func TestCustomCompareConditions(t *testing.T) {
	tests := []struct {
		name            string
		desired         *resource
		observed        *resource
		expectDelta     bool
		deltaFieldCount int
	}{
		{
			name: "user specified hostHeaderConfig, observed has both - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")}, // AWS returns this too
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "user specified values, observed has both - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("host-header"),
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "user specified pathPatternConfig, observed has both - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("path-pattern"),
								PathPatternConfig: &svcapitypes.PathPatternConditionConfig{
									Values: []*string{aws.String("/api/*")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("path-pattern"),
								PathPatternConfig: &svcapitypes.PathPatternConditionConfig{
									Values: []*string{aws.String("/api/*")},
								},
								Values: []*string{aws.String("/api/*")},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "multiple conditions with mixed formats - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
							},
							{
								Field:  aws.String("path-pattern"),
								Values: []*string{aws.String("/api/*")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")},
							},
							{
								Field: aws.String("path-pattern"),
								PathPatternConfig: &svcapitypes.PathPatternConditionConfig{
									Values: []*string{aws.String("/api/*")},
								},
								Values: []*string{aws.String("/api/*")},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "user specified hostHeaderConfig with different values - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("different.com")},
								},
								Values: []*string{aws.String("different.com")},
							},
						},
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
		{
			name: "user specified values with different values - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("path-pattern"),
								Values: []*string{aws.String("/api/*")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("path-pattern"),
								PathPatternConfig: &svcapitypes.PathPatternConditionConfig{
									Values: []*string{aws.String("/different/*")},
								},
								Values: []*string{aws.String("/different/*")},
							},
						},
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
		{
			name: "user specified both formats (workaround) - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name:    "nil desired resource should not panic",
			desired: nil,
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("host-header"),
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "nil observed resource should not panic",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("host-header"),
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			observed:        nil,
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "nil desired conditions and non-nil observed - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: nil,
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("host-header"),
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
		{
			name: "non-nil desired conditions and nil observed - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("host-header"),
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: nil,
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
		{
			name: "Both desired and  observed conditions are nil- no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: nil,
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: nil,
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "http-header condition - matching values - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("http-header"),
								HTTPHeaderConfig: &svcapitypes.HTTPHeaderConditionConfig{
									HTTPHeaderName: aws.String("X-Custom-Header"),
									Values:         []*string{aws.String("value1"), aws.String("value2")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("http-header"),
								HTTPHeaderConfig: &svcapitypes.HTTPHeaderConditionConfig{
									HTTPHeaderName: aws.String("X-Custom-Header"),
									Values:         []*string{aws.String("value1"), aws.String("value2")},
								},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "http-header condition - different values - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("http-header"),
								HTTPHeaderConfig: &svcapitypes.HTTPHeaderConditionConfig{
									HTTPHeaderName: aws.String("X-Custom-Header"),
									Values:         []*string{aws.String("value1")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("http-header"),
								HTTPHeaderConfig: &svcapitypes.HTTPHeaderConditionConfig{
									HTTPHeaderName: aws.String("X-Custom-Header"),
									Values:         []*string{aws.String("value2")},
								},
							},
						},
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
		{
			name: "http-request-method condition - matching - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("http-request-method"),
								HTTPRequestMethodConfig: &svcapitypes.HTTPRequestMethodConditionConfig{
									Values: []*string{aws.String("GET"), aws.String("POST")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("http-request-method"),
								HTTPRequestMethodConfig: &svcapitypes.HTTPRequestMethodConditionConfig{
									Values: []*string{aws.String("GET"), aws.String("POST")},
								},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "source-ip condition - matching - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("source-ip"),
								SourceIPConfig: &svcapitypes.SourceIPConditionConfig{
									Values: []*string{aws.String("192.168.1.0/24")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("source-ip"),
								SourceIPConfig: &svcapitypes.SourceIPConditionConfig{
									Values: []*string{aws.String("192.168.1.0/24")},
								},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "query-string condition - matching - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("query-string"),
								QueryStringConfig: &svcapitypes.QueryStringConditionConfig{
									Values: []*svcapitypes.QueryStringKeyValuePair{
										{
											Key:   aws.String("version"),
											Value: aws.String("v1"),
										},
									},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("query-string"),
								QueryStringConfig: &svcapitypes.QueryStringConditionConfig{
									Values: []*svcapitypes.QueryStringKeyValuePair{
										{
											Key:   aws.String("version"),
											Value: aws.String("v1"),
										},
									},
								},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "mixed condition types - host-header and http-header - no delta",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field:  aws.String("host-header"),
								Values: []*string{aws.String("example.com")},
							},
							{
								Field: aws.String("http-header"),
								HTTPHeaderConfig: &svcapitypes.HTTPHeaderConditionConfig{
									HTTPHeaderName: aws.String("X-Custom-Header"),
									Values:         []*string{aws.String("value1")},
								},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")},
							},
							{
								Field: aws.String("http-header"),
								HTTPHeaderConfig: &svcapitypes.HTTPHeaderConditionConfig{
									HTTPHeaderName: aws.String("X-Custom-Header"),
									Values:         []*string{aws.String("value1")},
								},
							},
						},
					},
				},
			},
			expectDelta:     false,
			deltaFieldCount: 0,
		},
		{
			name: "user specified both hostHeaderConfig and values with DIFFERENT values - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("different.com")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("host-header"),
								HostHeaderConfig: &svcapitypes.HostHeaderConditionConfig{
									Values: []*string{aws.String("example.com")},
								},
								Values: []*string{aws.String("example.com")},
							},
						},
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
		{
			name: "user specified both pathPatternConfig and values with DIFFERENT values - delta expected",
			desired: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("path-pattern"),
								PathPatternConfig: &svcapitypes.PathPatternConditionConfig{
									Values: []*string{aws.String("/api/*")},
								},
								Values: []*string{aws.String("/different/*")},
							},
						},
					},
				},
			},
			observed: &resource{
				ko: &svcapitypes.Rule{
					Spec: svcapitypes.RuleSpec{
						Conditions: []*svcapitypes.RuleCondition{
							{
								Field: aws.String("path-pattern"),
								PathPatternConfig: &svcapitypes.PathPatternConditionConfig{
									Values: []*string{aws.String("/api/*")},
								},
								Values: []*string{aws.String("/api/*")},
							},
						},
					},
				},
			},
			expectDelta:     true,
			deltaFieldCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delta := ackcompare.NewDelta()
			customCompareConditions(delta, tt.desired, tt.observed)

			if tt.expectDelta {
				assert.True(t, len(delta.Differences) > 0, "Expected delta but got none")
				if tt.deltaFieldCount > 0 {
					assert.Equal(t, tt.deltaFieldCount, len(delta.Differences), "Delta field count mismatch")
				}
			} else {
				assert.Equal(t, 0, len(delta.Differences), "Expected no delta but got: %v", delta.Differences)
			}
		})
	}
}

func urlRewrite(regex, replace string) *svcapitypes.RuleTransform {
	return &svcapitypes.RuleTransform{
		Type: aws.String("url-rewrite"),
		URLRewriteConfig: &svcapitypes.URLRewriteConfig{
			Rewrites: []*svcapitypes.RewriteConfig{{Regex: aws.String(regex), Replace: aws.String(replace)}},
		},
	}
}

func hostRewrite(regex, replace string) *svcapitypes.RuleTransform {
	return &svcapitypes.RuleTransform{
		Type: aws.String("host-header-rewrite"),
		HostHeaderRewriteConfig: &svcapitypes.HostHeaderRewriteConfig{
			Rewrites: []*svcapitypes.RewriteConfig{{Regex: aws.String(regex), Replace: aws.String(replace)}},
		},
	}
}

func ruleWithTransforms(t ...*svcapitypes.RuleTransform) *resource {
	return &resource{ko: &svcapitypes.Rule{Spec: svcapitypes.RuleSpec{Transforms: t}}}
}

func TestCustomCompareTransforms(t *testing.T) {
	tests := []struct {
		name     string
		desired  *resource
		latest   *resource
		wantDiff bool
	}{
		{"both empty", ruleWithTransforms(), ruleWithTransforms(), false},
		{"nil vs empty", ruleWithTransforms(), &resource{ko: &svcapitypes.Rule{}}, false},
		{"same", ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1")), ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1")), false},
		{
			"reordered by AWS",
			ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1"), hostRewrite("^.*$", "example.com")),
			ruleWithTransforms(hostRewrite("^.*$", "example.com"), urlRewrite("^/old/(.*)$", "/new/$1")),
			false,
		},
		{"regex changed", ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1")), ruleWithTransforms(urlRewrite("^/old2/(.*)$", "/new/$1")), true},
		{"added", ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1")), ruleWithTransforms(), true},
		{"removed", ruleWithTransforms(), ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1")), true},
		{
			"duplicate type",
			ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1"), urlRewrite("^/old/(.*)$", "/new/$1")),
			ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1"), hostRewrite("^.*$", "example.com")),
			true,
		},
		{"type changed", ruleWithTransforms(hostRewrite("^/old/(.*)$", "/new/$1")), ruleWithTransforms(urlRewrite("^/old/(.*)$", "/new/$1")), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delta := ackcompare.NewDelta()
			customCompareTransforms(delta, tt.desired, tt.latest)
			assert.Equal(t, tt.wantDiff, delta.DifferentAt("Spec.Transforms"))
		})
	}
}

func TestSetResetTransforms(t *testing.T) {
	removed := ackcompare.NewDelta()
	removed.Add("Spec.Transforms", nil, []*svcapitypes.RuleTransform{urlRewrite("^/old/(.*)$", "/new/$1")})

	tests := []struct {
		name      string
		delta     *ackcompare.Delta
		desired   *resource
		wantReset bool
	}{
		{"all transforms removed", removed, ruleWithTransforms(), true},
		{"transform changed", removed, ruleWithTransforms(urlRewrite("^/a$", "/b")), false},
		{"no transforms diff", ackcompare.NewDelta(), ruleWithTransforms(), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &svcsdk.ModifyRuleInput{}
			setResetTransforms(tt.delta, tt.desired, input)
			assert.Equal(t, tt.wantReset, aws.ToBool(input.ResetTransforms))
			if tt.wantReset {
				assert.Nil(t, input.Transforms)
			}
		})
	}
}

func TestCustomCompareConditionsRegexValues(t *testing.T) {
	cond := func(field string, regex ...string) *resource {
		return &resource{ko: &svcapitypes.Rule{Spec: svcapitypes.RuleSpec{Conditions: []*svcapitypes.RuleCondition{
			{Field: aws.String(field), RegexValues: aws.StringSlice(regex)},
		}}}}
	}
	for _, field := range []string{"host-header", "path-pattern"} {
		same := ackcompare.NewDelta()
		customCompareConditions(same, cond(field, "^/old/.*$"), cond(field, "^/old/.*$"))
		assert.False(t, same.DifferentAt("Spec.Conditions"), field)

		changed := ackcompare.NewDelta()
		customCompareConditions(changed, cond(field, "^/old/.*$"), cond(field, "^/new/.*$"))
		assert.True(t, changed.DifferentAt("Spec.Conditions"), field)
	}
}

func tgRef(name string) *ackv1alpha1.AWSResourceReferenceWrapper {
	return &ackv1alpha1.AWSResourceReferenceWrapper{
		From: &ackv1alpha1.AWSResourceReference{Name: aws.String(name)},
	}
}

func forwardAsReturned(order int64, arn string) *svcapitypes.Action {
	return &svcapitypes.Action{
		Type:           aws.String("forward"),
		Order:          aws.Int64(order),
		TargetGroupARN: aws.String(arn),
		ForwardConfig: &svcapitypes.ForwardActionConfig{
			TargetGroups: []*svcapitypes.TargetGroupTuple{
				{TargetGroupARN: aws.String(arn), Weight: aws.Int64(1)},
			},
			TargetGroupStickinessConfig: &svcapitypes.TargetGroupStickinessConfig{Enabled: aws.Bool(false)},
		},
	}
}

func weightedAsReturned(weightA, weightB int64) *svcapitypes.Action {
	return &svcapitypes.Action{
		Type:  aws.String("forward"),
		Order: aws.Int64(1),
		ForwardConfig: &svcapitypes.ForwardActionConfig{
			TargetGroups: []*svcapitypes.TargetGroupTuple{
				{TargetGroupARN: aws.String("arn:tg/a"), Weight: aws.Int64(weightA)},
				{TargetGroupARN: aws.String("arn:tg/b"), Weight: aws.Int64(weightB)},
			},
			TargetGroupStickinessConfig: &svcapitypes.TargetGroupStickinessConfig{Enabled: aws.Bool(false)},
		},
	}
}

func oidcConfig(secret *string, defaults bool) *svcapitypes.AuthenticateOIDCActionConfig {
	cfg := &svcapitypes.AuthenticateOIDCActionConfig{
		Issuer:                aws.String("https://idp.example.com"),
		AuthorizationEndpoint: aws.String("https://idp.example.com/auth"),
		TokenEndpoint:         aws.String("https://idp.example.com/token"),
		UserInfoEndpoint:      aws.String("https://idp.example.com/userinfo"),
		ClientID:              aws.String("client-id"),
		ClientSecret:          secret,
	}
	if defaults {
		cfg.OnUnauthenticatedRequest = aws.String("authenticate")
		cfg.Scope = aws.String("openid")
		cfg.SessionCookieName = aws.String("AWSELBAuthSessionCookie")
		cfg.SessionTimeout = aws.Int64(604800)
	}
	return cfg
}

func TestNewResourceDelta_Actions(t *testing.T) {
	tests := []struct {
		name        string
		desired     []*svcapitypes.Action
		observed    []*svcapitypes.Action
		expectDelta bool
	}{
		{
			name: "forwardConfig with resolved ref, as in the e2e manifest",
			desired: []*svcapitypes.Action{{
				Type: aws.String("forward"),
				ForwardConfig: &svcapitypes.ForwardActionConfig{
					TargetGroups: []*svcapitypes.TargetGroupTuple{
						{TargetGroupRef: tgRef("tg-a"), TargetGroupARN: aws.String("arn:tg/a"), Weight: aws.Int64(1)},
					},
				},
			}},
			observed:    []*svcapitypes.Action{forwardAsReturned(1, "arn:tg/a")},
			expectDelta: false,
		},
		{
			name: "action-level resolved ref",
			desired: []*svcapitypes.Action{
				{Type: aws.String("forward"), TargetGroupRef: tgRef("tg-a"), TargetGroupARN: aws.String("arn:tg/a")},
			},
			observed:    []*svcapitypes.Action{forwardAsReturned(1, "arn:tg/a")},
			expectDelta: false,
		},
		{
			name: "targetGroupARN only",
			desired: []*svcapitypes.Action{
				{Type: aws.String("forward"), TargetGroupARN: aws.String("arn:tg/a")},
			},
			observed:    []*svcapitypes.Action{forwardAsReturned(1, "arn:tg/a")},
			expectDelta: false,
		},
		{
			name: "resolved ref points at another target group",
			desired: []*svcapitypes.Action{
				{Type: aws.String("forward"), TargetGroupRef: tgRef("tg-b"), TargetGroupARN: aws.String("arn:tg/b")},
			},
			observed:    []*svcapitypes.Action{forwardAsReturned(1, "arn:tg/a")},
			expectDelta: true,
		},
		{
			name: "weighted target groups declared out of ARN order",
			desired: []*svcapitypes.Action{{
				Type: aws.String("forward"),
				ForwardConfig: &svcapitypes.ForwardActionConfig{
					TargetGroups: []*svcapitypes.TargetGroupTuple{
						{TargetGroupARN: aws.String("arn:tg/b"), Weight: aws.Int64(1)},
						{TargetGroupARN: aws.String("arn:tg/a"), Weight: aws.Int64(2)},
					},
				},
			}},
			observed:    []*svcapitypes.Action{weightedAsReturned(2, 1)},
			expectDelta: false,
		},
		{
			name: "weights changed on the load balancer",
			desired: []*svcapitypes.Action{{
				Type: aws.String("forward"),
				ForwardConfig: &svcapitypes.ForwardActionConfig{
					TargetGroups: []*svcapitypes.TargetGroupTuple{
						{TargetGroupARN: aws.String("arn:tg/a"), Weight: aws.Int64(2)},
						{TargetGroupARN: aws.String("arn:tg/b"), Weight: aws.Int64(1)},
					},
				},
			}},
			observed:    []*svcapitypes.Action{weightedAsReturned(1, 1)},
			expectDelta: true,
		},
		{
			name: "partial redirect, service fills keywords",
			desired: []*svcapitypes.Action{{
				Type: aws.String("redirect"),
				RedirectConfig: &svcapitypes.RedirectActionConfig{
					Protocol: aws.String("HTTPS"), StatusCode: aws.String("HTTP_301"),
				},
			}},
			observed: []*svcapitypes.Action{{
				Type:  aws.String("redirect"),
				Order: aws.Int64(1),
				RedirectConfig: &svcapitypes.RedirectActionConfig{
					Protocol: aws.String("HTTPS"), Port: aws.String("#{port}"), Host: aws.String("#{host}"),
					Path: aws.String("/#{path}"), Query: aws.String("#{query}"), StatusCode: aws.String("HTTP_301"),
				},
			}},
			expectDelta: false,
		},
		{
			name: "fixed response without contentType",
			desired: []*svcapitypes.Action{{
				Type:                aws.String("fixed-response"),
				FixedResponseConfig: &svcapitypes.FixedResponseActionConfig{StatusCode: aws.String("404")},
			}},
			observed: []*svcapitypes.Action{{
				Type:  aws.String("fixed-response"),
				Order: aws.Int64(1),
				FixedResponseConfig: &svcapitypes.FixedResponseActionConfig{
					StatusCode: aws.String("404"), ContentType: aws.String("text/plain"),
				},
			}},
			expectDelta: false,
		},
		{
			name: "authenticate-oidc then forward without order, returned in another order",
			desired: []*svcapitypes.Action{
				{Type: aws.String("authenticate-oidc"), AuthenticateOIDCConfig: oidcConfig(aws.String("s3cret"), false)},
				{Type: aws.String("forward"), TargetGroupARN: aws.String("arn:tg/a")},
			},
			observed: []*svcapitypes.Action{
				forwardAsReturned(2, "arn:tg/a"),
				{Type: aws.String("authenticate-oidc"), Order: aws.Int64(1), AuthenticateOIDCConfig: oidcConfig(nil, true)},
			},
			expectDelta: false,
		},
		{
			name: "action count differs",
			desired: []*svcapitypes.Action{
				{Type: aws.String("forward"), TargetGroupARN: aws.String("arn:tg/a")},
			},
			observed: []*svcapitypes.Action{
				{Type: aws.String("authenticate-oidc"), Order: aws.Int64(1), AuthenticateOIDCConfig: oidcConfig(nil, true)},
				forwardAsReturned(2, "arn:tg/a"),
			},
			expectDelta: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			desired := &resource{ko: &svcapitypes.Rule{Spec: svcapitypes.RuleSpec{Actions: tc.desired}}}
			observed := &resource{ko: &svcapitypes.Rule{Spec: svcapitypes.RuleSpec{Actions: tc.observed}}}

			delta := newResourceDelta(desired, observed)
			assert.Equal(t, tc.expectDelta, delta.DifferentAt("Spec.Actions"))
			assert.Equal(t, tc.expectDelta, delta.DifferentAt("Spec"), "unexpected delta: %v", delta.Differences)
		})
	}
}
