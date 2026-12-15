package resourcepolicy

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
)

// PolicyID is a CPAMP-owned, opaque, non-reusable policy identifier.
type PolicyID string

var ErrInvalidPolicyID = errors.New("invalid PolicyID")

func NewPolicyID() (PolicyID, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate PolicyID: %w", err)
	}
	return PolicyID(hex.EncodeToString(bytes[:])), nil
}

func ParsePolicyID(raw string) (PolicyID, error) {
	id := PolicyID(raw)
	if err := id.Validate(); err != nil {
		return "", err
	}
	return id, nil
}

func (id PolicyID) String() string { return string(id) }

func (id PolicyID) Validate() error {
	if len(id) != 32 {
		return fmt.Errorf("%w: expected 32 lowercase hexadecimal characters", ErrInvalidPolicyID)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return fmt.Errorf("%w: expected 32 lowercase hexadecimal characters", ErrInvalidPolicyID)
		}
	}
	return nil
}

// RuleID is a CPAMP-owned, opaque, non-reusable identifier for a single rule
// within a policy (quota rule or traffic rule). Distinct from PolicyID so
// policy and rule identities cannot be confused at compile time.
type RuleID string

var ErrInvalidRuleID = errors.New("invalid RuleID")

func NewRuleID() (RuleID, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate RuleID: %w", err)
	}
	return RuleID(hex.EncodeToString(bytes[:])), nil
}

func ParseRuleID(raw string) (RuleID, error) {
	id := RuleID(raw)
	if err := id.Validate(); err != nil {
		return "", err
	}
	return id, nil
}

func (id RuleID) String() string { return string(id) }

func (id RuleID) Validate() error {
	if len(id) != 32 {
		return fmt.Errorf("%w: expected 32 lowercase hexadecimal characters", ErrInvalidRuleID)
	}
	for i := range len(id) {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return fmt.Errorf("%w: expected 32 lowercase hexadecimal characters", ErrInvalidRuleID)
		}
	}
	return nil
}

// PoolID is a CPAMP-owned, opaque, non-reusable shared quota pool identifier.
type PoolID string

var ErrInvalidPoolID = errors.New("invalid PoolID")

func NewPoolID() (PoolID, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate PoolID: %w", err)
	}
	return PoolID(hex.EncodeToString(bytes[:])), nil
}

func ParsePoolID(raw string) (PoolID, error) {
	id := PoolID(raw)
	if err := id.Validate(); err != nil {
		return "", err
	}
	return id, nil
}

func (id PoolID) String() string { return string(id) }

func (id PoolID) Validate() error {
	if len(id) != 32 {
		return fmt.Errorf("%w: expected 32 lowercase hexadecimal characters", ErrInvalidPoolID)
	}
	for i := range len(id) {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return fmt.Errorf("%w: expected 32 lowercase hexadecimal characters", ErrInvalidPoolID)
		}
	}
	return nil
}
