package credentiallineage

import "errors"

var ErrHistoryStale = errors.New("credential history decision is stale or unavailable")

// HistoryCandidate is internal evidence, never a response payload.
type HistoryCandidate struct {
	Candidate               DiscoveryCandidate
	State, Reason, Evidence string
	OldTokens, NewTokens    int64
}

// HistoryItem is the masked view used for both operator surfaces. Revision
// identifies the assessment displayed to the operator, not the active key.
type HistoryItem struct {
	ID         string `json:"id"`
	Provider   string `json:"provider"`
	Account    string `json:"account"`
	OldIndex   string `json:"oldIndex"`
	NewIndex   string `json:"newIndex"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	OldCalls   int64  `json:"oldCalls"`
	NewCalls   int64  `json:"newCalls"`
	OldTokens  int64  `json:"oldTokens"`
	NewTokens  int64  `json:"newTokens"`
	OldFirstMS int64  `json:"oldFirstMs"`
	OldLastMS  int64  `json:"oldLastMs"`
	NewFirstMS int64  `json:"newFirstMs"`
	NewLastMS  int64  `json:"newLastMs"`
	Revision   int64  `json:"revision"`
}

type HistoryStatus struct {
	State    string        `json:"state"`
	Revision int64         `json:"revision"`
	Items    []HistoryItem `json:"items"`
}
