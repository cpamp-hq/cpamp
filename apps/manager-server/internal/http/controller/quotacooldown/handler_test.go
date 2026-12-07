package quotacooldown

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

func TestParseCooldownEvidenceDropsMismatchedRecoverySource(t *testing.T) {
	evidence := parseCooldownEvidence(
		`{"provider":"xai","code":"subscription:free-usage-exhausted","recover_at_ms":1900000000000,"recover_at_estimated":false}`,
		2_000_000_000_000,
	)
	if evidence == nil {
		t.Fatal("valid xAI evidence was rejected")
	}
	if evidence.RecoverAtMS != 0 || evidence.RecoverAtEstimated {
		t.Fatalf("mismatched recovery source was exposed: %#v", evidence)
	}
}

func TestParseCooldownEvidenceRejectsOtherProviderCodes(t *testing.T) {
	evidence := parseCooldownEvidence(
		`{"provider":"xai","code":"rate-limited","model":"sk-sensitive-token"}`,
		2_000_000_000_000,
	)
	if evidence != nil {
		t.Fatalf("unrelated provider evidence was exposed: %#v", evidence)
	}
}

type spyCooldownRecoveryService struct {
	calls        int
	authFileName string
	authIndex    string
	provider     string
	expected     *model.QuotaCooldownRecoveryExpectation
	recovered    bool
}

func (s *spyCooldownRecoveryService) RecoverOwnedCooldown(
	_ context.Context,
	authFileName string,
	authIndex string,
	provider string,
	expected *model.QuotaCooldownRecoveryExpectation,
) (bool, error) {
	s.calls++
	s.authFileName = authFileName
	s.authIndex = authIndex
	s.provider = provider
	if expected != nil {
		copied := *expected
		s.expected = &copied
	}
	return s.recovered, nil
}

func TestMapCooldownExposesCodexIdentityAndConflict(t *testing.T) {
	valid := mapCooldown(model.QuotaCooldown{
		ID:               11,
		UpdatedAtMS:      999,
		AuthFileName:     "codex.json",
		AuthIndex:        "auth-1",
		AccountSnapshot:  "Alice@Example.com",
		Provider:         "codex",
		EvidenceJSON:     `{"workspace":"workspace-1","member":"alice@example.com"}`,
		PreDisabledState: true,
	})
	if valid.CooldownID != 11 || valid.UpdatedAtMs != 999 || valid.AccountID != "workspace-1" || valid.AccountSnapshot != "alice@example.com" || valid.IdentityConflict || !valid.EarlyRecoveryBlocked {
		t.Fatalf("unexpected valid mapping: %#v", valid)
	}

	conflict := mapCooldown(model.QuotaCooldown{
		ID:              12,
		UpdatedAtMS:     1000,
		AuthFileName:    "codex.json",
		AuthIndex:       "auth-1",
		AccountSnapshot: "other@example.com",
		Provider:        "codex",
		EvidenceJSON:    `{"workspace":"workspace-1","member":"alice@example.com"}`,
	})
	if !conflict.IdentityConflict || conflict.AccountID != "" {
		t.Fatalf("unexpected conflicting mapping: %#v", conflict)
	}
}

func TestConditionalRecoveryRequiresCompleteGeneration(t *testing.T) {
	badBodies := []string{
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional"}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":null,"cooldownId":42,"updatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","cooldownId":42,"updatedAtMs":123,"expectedAccountId":null}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","cooldownId":42,"updatedAtMs":123,"expectedAccountSnapshot":null}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","expectedCooldownId":42}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","expectedUpdatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","expectedCooldownId":null,"expectedUpdatedAtMs":null}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional","expectedCooldownId":0,"expectedUpdatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional","expectedCooldownId":"42","expectedUpdatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional","cooldownId":0,"updatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional","cooldownId":"42","updatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"typo","cooldownId":42,"updatedAtMs":123}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","cooldownId":42,"updatedAtMs":123,"expectedCooldownId":43}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","cooldownId":42,"updatedAtMs":123,"expectedUpdatedAtMs":124}`,
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional","cooldownId":42,"updatedAtMs":123,"expectedAccountId":"   "}`,
	}

	for _, body := range badBodies {
		spy := &spyCooldownRecoveryService{recovered: true}
		h := &Handler{App: &app.Context{QuotaCooldownRecoveryService: spy}}
		req := httptest.NewRequest(http.MethodPost, "/usage-service/quota-cooldowns/recover", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		h.handleRecover(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s status = %d, want 400 (response: %s)", body, rec.Code, rec.Body.String())
		}
		if spy.calls != 0 {
			t.Fatalf("body %s called recovery service %d times, want 0", body, spy.calls)
		}
	}

	spy := &spyCooldownRecoveryService{recovered: true}
	h := &Handler{App: &app.Context{QuotaCooldownRecoveryService: spy}}
	req := httptest.NewRequest(http.MethodPost, "/usage-service/quota-cooldowns/recover", bytes.NewBufferString(
		`{"authFileName":"codex.json","authIndex":"auth-1","provider":"codex","mode":"conditional","cooldownId":42,"updatedAtMs":123,"expectedAccountId":"workspace-1","expectedAccountSnapshot":"ALICE@example.com"}`,
	))
	rec := httptest.NewRecorder()
	h.handleRecover(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid conditional request status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if spy.calls != 1 || spy.expected == nil || !spy.expected.Conditional || spy.expected.ID != 42 || spy.expected.UpdatedAtMS != 123 || spy.expected.AccountID != "workspace-1" || spy.expected.AccountSnapshot != "alice@example.com" {
		t.Fatalf("unexpected forwarded expectation: calls=%d expected=%#v", spy.calls, spy.expected)
	}
}
