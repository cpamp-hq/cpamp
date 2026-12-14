package gatewaydecision

import (
	"errors"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
)

func TestQuotaDecisionEventV2ValidationAndSemantics(t *testing.T) {
	ruleA, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("NewRuleID: %v", err)
	}
	ruleB, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatalf("NewRuleID: %v", err)
	}

	e := validEvent()
	e.SchemaVersion = SchemaVersionV2
	e.RuleID = ruleA
	if err := e.Validate(); err != nil {
		t.Fatalf("valid v2 event rejected: %v", err)
	}

	// Schema v2 without RuleID fails.
	missingRule := e
	missingRule.RuleID = ""
	if err := missingRule.Validate(); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("v2 missing RuleID: err = %v, want ErrInvalidEvent", err)
	}

	// Schema v1 with RuleID fails.
	v1WithRule := validEvent()
	v1WithRule.RuleID = ruleA
	if err := v1WithRule.Validate(); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("v1 with RuleID: err = %v, want ErrInvalidEvent", err)
	}

	// Future schema v3 fails.
	future := e
	future.SchemaVersion = 3
	if err := future.Validate(); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("schema v3: err = %v, want ErrInvalidEvent", err)
	}

	// SameSemanticContent distinguishes RuleID.
	other := e
	other.RuleID = ruleB
	if e.SameSemanticContent(other) {
		t.Fatal("SameSemanticContent must detect RuleID change")
	}
}
