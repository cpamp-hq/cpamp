package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	codexQuotaResponseLimit = 1 << 20
	codexUsageEndpointURL   = "https://chatgpt.com/backend-api/wham/usage"
	codexQuotaUserAgent     = "codex_cli_rs/0.76.0 (Debian 13.0.0; x86_64) WindowsTerminal"
)

// FetchCodexUsagePayload reads the live Codex usage payload for one CPA auth
// index via CPA's management api-call endpoint (trying v8 then falling back to
// legacy v0). It returns the decoded upstream JSON object only when both CPA
// and the upstream Codex API respond with 2xx.
func FetchCodexUsagePayload(ctx context.Context, baseURL, managementKey, authIndex, accountID string) (map[string]any, error) {
	authIndex = strings.TrimSpace(authIndex)
	managementKey = strings.TrimSpace(managementKey)
	if authIndex == "" || managementKey == "" {
		return nil, errors.New("management key and auth index are required")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	headers := map[string]string{
		"Authorization": "Bearer $TOKEN$",
		"Content-Type":  "application/json",
		"User-Agent":    codexQuotaUserAgent,
	}
	if trimmedAccountID := strings.TrimSpace(accountID); trimmedAccountID != "" {
		headers["Chatgpt-Account-Id"] = trimmedAccountID
	}
	payload, err := json.Marshal(map[string]any{
		"authIndex": authIndex,
		"method":    http.MethodGet,
		"url":       codexUsageEndpointURL,
		"header":    headers,
	})
	if err != nil {
		return nil, ErrProofUnavailable
	}

	var resp externalUsageResponse
	runRequest := func(requestCtx context.Context, targetBaseURL, targetKey string) error {
		var callErr error
		resp, callErr = externalUsageRequest(requestCtx, http.MethodPost, targetBaseURL, targetKey, "/v8/management/requests/api-call", payload, true, codexQuotaResponseLimit)
		if callErr != nil {
			return callErr
		}
		if resp.legacyFallback {
			resp, callErr = externalUsageRequest(requestCtx, http.MethodPost, targetBaseURL, targetKey, "/v0/management/api-call", payload, false, codexQuotaResponseLimit)
			if callErr != nil {
				return callErr
			}
		}
		return nil
	}
	if gate := ExternalSavedCredentialGateFromContext(ctx); gate != nil {
		err = gate(ctx, func(requestCtx context.Context, target ExternalSavedCredentialTarget) error {
			return runRequest(requestCtx, target.BaseURL, target.ManagementKey)
		})
	} else {
		err = runRequest(ctx, baseURL, managementKey)
	}
	if err != nil {
		return nil, err
	}
	if resp.statusCode < 200 || resp.statusCode >= 300 {
		return nil, ErrProofUnavailable
	}
	envelope, ok := claudeQuotaJSON(resp.body).(map[string]any)
	if !ok {
		return nil, ErrProofUnavailable
	}
	statusValue := envelope["status_code"]
	if statusValue == nil {
		statusValue = envelope["statusCode"]
	}
	status, ok := statusValue.(json.Number)
	if !ok {
		return nil, ErrProofUnavailable
	}
	code, err := status.Int64()
	if err != nil || code < 200 || code >= 300 {
		return nil, ErrProofUnavailable
	}
	body := envelope["body"]
	if text, ok := body.(string); ok {
		body = claudeQuotaJSON([]byte(text))
	}
	usagePayload, ok := body.(map[string]any)
	if !ok {
		return nil, ErrProofUnavailable
	}
	return usagePayload, nil
}
