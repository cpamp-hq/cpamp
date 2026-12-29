package updatecheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	V2Repository = "https://github.com/cpamp-hq/cpamp"
	V2IndexURL   = "https://raw.githubusercontent.com/cpamp-hq/cpamp/update-channel/update-index-v2.json"

	defaultV2FetchTimeout = 15 * time.Second
)

var (
	v2SHA256Pattern       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	v2SourceCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ErrInvalidV2Version   = errors.New("invalid v2 release version")
)

// V2FeedStore persists the 1.x v2-feed cache and notification tracking under an
// isolated settings key so it never collides with 1.x or migrated v2 update state.
type V2FeedStore interface {
	LoadV2UpdateFeed(context.Context) ([]byte, error)
	SaveV2UpdateFeed(context.Context, []byte) error
}

type V2IndexTarget struct {
	Version           string `json:"version"`
	SchemaVersion     int    `json:"schema_version"`
	ReleaseInfoPath   string `json:"release_info_path"`
	ReleaseInfoSHA256 string `json:"release_info_sha256"`
}

type V2Index struct {
	SchemaVersion int                       `json:"schema_version"`
	Revision      int64                     `json:"revision"`
	GeneratedAt   time.Time                 `json:"generated_at"`
	Channels      map[string]*V2IndexTarget `json:"channels"`
}

type V2ReleaseBrief struct {
	Version           string            `json:"version"`
	Stage             string            `json:"stage"`
	Summary           map[string]string `json:"summary"`
	Notes             map[string]string `json:"notes"`
	UpgradeGuideURL   string            `json:"upgrade_guide_url"`
	MinimumCPAVersion *string           `json:"minimum_cpa_version,omitempty"`
	ReleaseInfoSHA256 string            `json:"release_info_sha256,omitempty"`
}

type V2FeedState struct {
	SchemaVersion     int                       `json:"schema_version"`
	Muted             bool                      `json:"muted"`
	LastAttempt       time.Time                 `json:"last_attempt_at"`
	LastSuccess       time.Time                 `json:"last_success_at"`
	LastError         string                    `json:"last_error,omitempty"`
	Index             *V2Index                  `json:"index,omitempty"`
	Releases          map[string]V2ReleaseBrief `json:"releases"`
	NotifiedVersions  []string                  `json:"notified_versions,omitempty"`
	DismissedVersions []string                  `json:"dismissed_versions,omitempty"`
}

type V2FeedStatus struct {
	Muted       bool            `json:"muted"`
	State       string          `json:"state"`
	LastSuccess time.Time       `json:"last_success_at"`
	LastError   string          `json:"last_error,omitempty"`
	Stale       bool            `json:"stale"`
	Release     *V2ReleaseBrief `json:"release,omitempty"`
}

type v2RawIndex struct {
	SchemaVersion int                        `json:"schema_version"`
	Revision      int64                      `json:"revision"`
	GeneratedAt   time.Time                  `json:"generated_at"`
	Channels      map[string]json.RawMessage `json:"channels"`
}

type v2RawReleaseInfo struct {
	SchemaVersion int `json:"schema_version"`
	Release       struct {
		Version      string `json:"version"`
		Stage        string `json:"stage"`
		SourceCommit string `json:"source_commit"`
	} `json:"release"`
	Content struct {
		Summary map[string]string `json:"summary"`
		Notes   map[string]string `json:"notes"`
	} `json:"content"`
	Update struct {
		UpgradeGuideURL string `json:"upgrade_guide_url"`
	} `json:"update"`
	Compatibility struct {
		MinimumCPAVersion *string `json:"minimum_cpa_version"`
	} `json:"compatibility"`
}

// isV2StableVersion strictly matches canonical v2.x.y stable tags aligned with
// the v2 publisher contract (major must be exactly 2, no prerelease or build metadata).
func isV2StableVersion(tag string) bool {
	if !strings.HasPrefix(tag, "v") || strings.Contains(tag, "+") {
		return false
	}
	v, err := ParseVersion(tag)
	if err != nil || v.Stage != "stable" || len(v.core) != 3 {
		return false
	}
	return v.core[0] == "2"
}

func hasV2DotPathSegment(rawPath string) bool {
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func safeV2UpgradeGuideURL(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return false
	}
	if strings.ContainsAny(raw, `\#?`+"\r\n\t ") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	lowerRawPath := strings.ToLower(u.RawPath)
	if strings.Contains(lowerRawPath, "%2e") || strings.Contains(lowerRawPath, "%2f") || hasV2DotPathSegment(u.Path) {
		return false
	}
	cleanPath := path.Clean(u.Path)
	switch u.Host {
	case "github.com":
		return strings.HasPrefix(cleanPath, "/cpamp-hq/cpamp/") && len(cleanPath) > len("/cpamp-hq/cpamp/")
	case "cpamp-docs.seakee.dev":
		return strings.HasPrefix(cleanPath, "/") && cleanPath != "/"
	default:
		return false
	}
}

// CheckNoDuplicateObjectKeys walks raw JSON and rejects any object containing duplicate keys.
func CheckNoDuplicateObjectKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := scanJSONValueNoDupKeys(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON content")
	}
	return nil
}

func scanJSONValueNoDupKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyTok.(string)
			if !ok {
				return errors.New("expected string object key")
			}
			if _, exists := seen[key]; exists {
				return errors.New("duplicate JSON object key")
			}
			seen[key] = struct{}{}
			if err := scanJSONValueNoDupKeys(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim('}') {
			return errors.New("unclosed JSON object")
		}
	case '[':
		for dec.More() {
			if err := scanJSONValueNoDupKeys(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim(']') {
			return errors.New("unclosed JSON array")
		}
	}
	return nil
}

func parseV2Index(raw []byte) (V2Index, error) {
	if err := CheckNoDuplicateObjectKeys(raw); err != nil {
		return V2Index{}, errors.New("invalid v2 update JSON")
	}
	var wire v2RawIndex
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return V2Index{}, errors.New("invalid v2 update JSON")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return V2Index{}, errors.New("trailing v2 update JSON")
	}
	stableRaw, ok := wire.Channels["stable"]
	if !ok {
		return V2Index{}, errors.New("missing v2 stable channel")
	}
	var stableTarget *V2IndexTarget
	trimmed := bytes.TrimSpace(stableRaw)
	if !bytes.Equal(trimmed, []byte("null")) {
		var parsedTarget V2IndexTarget
		tDec := json.NewDecoder(bytes.NewReader(trimmed))
		tDec.DisallowUnknownFields()
		if err := tDec.Decode(&parsedTarget); err != nil {
			return V2Index{}, errors.New("invalid v2 stable target")
		}
		if err := tDec.Decode(new(any)); err != io.EOF {
			return V2Index{}, errors.New("invalid v2 stable target")
		}
		stableTarget = &parsedTarget
	}
	idx := V2Index{
		SchemaVersion: wire.SchemaVersion,
		Revision:      wire.Revision,
		GeneratedAt:   wire.GeneratedAt,
		Channels: map[string]*V2IndexTarget{
			"stable": stableTarget,
		},
	}
	if err := idx.Validate(); err != nil {
		return V2Index{}, err
	}
	return idx, nil
}

func (idx V2Index) Validate() error {
	if idx.SchemaVersion != 2 || idx.Revision < 1 || idx.GeneratedAt.IsZero() {
		return errors.New("invalid v2 update index")
	}
	target, ok := idx.Channels["stable"]
	if !ok {
		return errors.New("missing v2 stable channel")
	}
	if target == nil {
		return nil
	}
	if !isV2StableVersion(target.Version) {
		return errors.New("invalid v2 stable target version")
	}
	if target.SchemaVersion != 2 {
		return errors.New("invalid v2 stable target schema")
	}
	if target.ReleaseInfoPath != "releases/download/"+target.Version+"/release-info.json" {
		return errors.New("invalid v2 stable target path")
	}
	if !v2SHA256Pattern.MatchString(target.ReleaseInfoSHA256) {
		return errors.New("invalid v2 stable target digest")
	}
	return nil
}

func (b V2ReleaseBrief) Validate(tag string) error {
	if !isV2StableVersion(tag) || b.Version != tag || b.Stage != "stable" {
		return errors.New("invalid v2 release identity")
	}
	for _, lang := range []string{"zh", "en"} {
		if strings.TrimSpace(b.Summary[lang]) == "" || len(b.Summary[lang]) > 4096 {
			return errors.New("invalid v2 release summary")
		}
		expectedNote := V2Repository + "/blob/" + tag + "/docs/release-notes/" + tag + "-" + lang + ".md"
		if b.Notes[lang] != expectedNote {
			return errors.New("invalid v2 release notes")
		}
	}
	if !safeV2UpgradeGuideURL(b.UpgradeGuideURL) {
		return errors.New("invalid v2 upgrade guide")
	}
	if b.MinimumCPAVersion != nil {
		if _, err := ParseVersion(*b.MinimumCPAVersion); err != nil {
			return errors.New("invalid v2 minimum cpa version")
		}
	}
	if b.ReleaseInfoSHA256 != "" && !v2SHA256Pattern.MatchString(b.ReleaseInfoSHA256) {
		return errors.New("invalid v2 release digest")
	}
	return nil
}

func parseV2ReleaseBrief(raw []byte, tag, expectedDigest string) (V2ReleaseBrief, error) {
	sum := sha256.Sum256(raw)
	actualDigest := "sha256:" + hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualDigest, expectedDigest) {
		return V2ReleaseBrief{}, errors.New("v2 release info digest mismatch")
	}
	if err := CheckNoDuplicateObjectKeys(raw); err != nil {
		return V2ReleaseBrief{}, errors.New("invalid v2 release JSON")
	}
	var parsed v2RawReleaseInfo
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&parsed); err != nil {
		return V2ReleaseBrief{}, errors.New("invalid v2 release JSON")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return V2ReleaseBrief{}, errors.New("trailing v2 release JSON")
	}
	if parsed.SchemaVersion != 2 || parsed.Release.Version != tag || parsed.Release.Stage != "stable" || !v2SourceCommitPattern.MatchString(parsed.Release.SourceCommit) {
		return V2ReleaseBrief{}, errors.New("invalid v2 release identity")
	}
	summary := map[string]string{
		"zh": parsed.Content.Summary["zh"],
		"en": parsed.Content.Summary["en"],
	}
	notes := map[string]string{
		"zh": parsed.Content.Notes["zh"],
		"en": parsed.Content.Notes["en"],
	}
	var minCPA *string
	if parsed.Compatibility.MinimumCPAVersion != nil {
		v := *parsed.Compatibility.MinimumCPAVersion
		minCPA = &v
	}
	brief := V2ReleaseBrief{
		Version:           parsed.Release.Version,
		Stage:             parsed.Release.Stage,
		Summary:           summary,
		Notes:             notes,
		UpgradeGuideURL:   parsed.Update.UpgradeGuideURL,
		MinimumCPAVersion: minCPA,
		ReleaseInfoSHA256: actualDigest,
	}
	if err := brief.Validate(tag); err != nil {
		return V2ReleaseBrief{}, err
	}
	return brief, nil
}

func defaultV2FeedState() V2FeedState {
	return V2FeedState{
		SchemaVersion: 1,
		Releases:      map[string]V2ReleaseBrief{},
	}
}

func cloneV2Index(src *V2Index) *V2Index {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Channels = map[string]*V2IndexTarget{}
	if target := src.Channels["stable"]; target != nil {
		t := *target
		cp.Channels["stable"] = &t
	} else {
		cp.Channels["stable"] = nil
	}
	return &cp
}

func cloneV2ReleaseBrief(src V2ReleaseBrief) *V2ReleaseBrief {
	cp := src
	if src.Summary != nil {
		cp.Summary = make(map[string]string, len(src.Summary))
		for k, v := range src.Summary {
			cp.Summary[k] = v
		}
	}
	if src.Notes != nil {
		cp.Notes = make(map[string]string, len(src.Notes))
		for k, v := range src.Notes {
			cp.Notes[k] = v
		}
	}
	if src.MinimumCPAVersion != nil {
		v := *src.MinimumCPAVersion
		cp.MinimumCPAVersion = &v
	}
	return &cp
}

func appendTrackedVersion(list []string, tag string) []string {
	if slices.Contains(list, tag) {
		return list
	}
	return append(append([]string(nil), list...), tag)
}

func (s *Service) v2FeedStore() (V2FeedStore, bool) {
	if s.store == nil {
		return nil, false
	}
	fs, ok := s.store.(V2FeedStore)
	return fs, ok
}

// loadV2Locked loads the persisted v2 feed row if not already loaded.
// On any read or decode failure, v2Loaded stays false so no subsequent write
// can overwrite the persisted row with default state.
func (s *Service) loadV2Locked(ctx context.Context) error {
	if s.v2Loaded {
		return nil
	}
	st := defaultV2FeedState()
	if fs, ok := s.v2FeedStore(); ok {
		data, err := fs.LoadV2UpdateFeed(ctx)
		if err != nil {
			s.v2LoadError = "v2 feed state unavailable"
			return errors.New(s.v2LoadError)
		}
		if len(data) > 0 {
			var decoded V2FeedState
			if err = json.Unmarshal(data, &decoded); err != nil || decoded.SchemaVersion != 1 {
				s.v2LoadError = "invalid persisted v2 feed state"
				return errors.New(s.v2LoadError)
			}
			if decoded.Releases == nil {
				decoded.Releases = map[string]V2ReleaseBrief{}
			}
			if decoded.Index != nil {
				if err = decoded.Index.Validate(); err != nil {
					s.v2LoadError = "invalid persisted v2 feed state"
					return errors.New(s.v2LoadError)
				}
			}
			for tag, rel := range decoded.Releases {
				if err = rel.Validate(tag); err != nil {
					s.v2LoadError = "invalid persisted v2 feed state"
					return errors.New(s.v2LoadError)
				}
			}
			st = decoded
		}
	}
	s.v2State = st
	s.v2LoadError = ""
	s.v2Loaded = true
	return nil
}

func (s *Service) saveV2Locked(ctx context.Context) error {
	if !s.v2Loaded {
		return errors.New("v2 feed state not loaded")
	}
	fs, ok := s.v2FeedStore()
	if !ok {
		return nil
	}
	data, err := json.Marshal(s.v2State)
	if err == nil {
		err = fs.SaveV2UpdateFeed(ctx, data)
	}
	s.v2PersistenceFailed = err != nil
	return err
}

func (s *Service) v2SnapshotLocked() *V2FeedStatus {
	if !s.v2Loaded {
		return &V2FeedStatus{
			State:     "never_checked",
			LastError: s.v2LoadError,
			Stale:     true,
		}
	}
	out := &V2FeedStatus{
		Muted:       s.v2State.Muted,
		State:       "never_checked",
		LastSuccess: s.v2State.LastSuccess,
		LastError:   s.v2State.LastError,
		Stale:       s.v2State.LastSuccess.IsZero() || s.now().Sub(s.v2State.LastSuccess) > 7*time.Hour,
	}
	if s.v2PersistenceFailed {
		out.LastError = "v2 feed state persistence failed"
	}
	if s.v2State.Index == nil {
		return out
	}
	target := s.v2State.Index.Channels["stable"]
	if target == nil {
		out.State = "no_candidate"
		return out
	}
	brief, ok := s.v2State.Releases[target.Version]
	if !ok {
		return out
	}
	out.State = "available"
	out.Release = cloneV2ReleaseBrief(brief)
	return out
}

func (s *Service) v2Status(ctx context.Context) *V2FeedStatus {
	s.v2Mu.Lock()
	defer s.v2Mu.Unlock()
	_ = s.loadV2Locked(ctx)
	return s.v2SnapshotLocked()
}

func (s *Service) fetchBytes(ctx context.Context, raw string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("v2 update network request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("v2 update source returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 256*1024+1))
	if err != nil {
		return nil, errors.New("v2 update download failed")
	}
	if len(data) > 256*1024 {
		return nil, errors.New("v2 update metadata too large")
	}
	return data, nil
}

func v2IndexEqualStable(a, b *V2Index) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.SchemaVersion != b.SchemaVersion || a.Revision != b.Revision || !a.GeneratedAt.Equal(b.GeneratedAt) {
		return false
	}
	rawA, _ := json.Marshal(a.Channels["stable"])
	rawB, _ := json.Marshal(b.Channels["stable"])
	return bytes.Equal(rawA, rawB)
}

func (s *Service) triggerV2CheckAsync(parent context.Context) {
	if s.v2IndexURL == "" {
		return
	}
	cur, err := ParseVersion(s.current)
	if err != nil || cur.Stage == "" {
		return
	}
	if !s.v2Checking.CompareAndSwap(false, true) {
		return
	}
	s.v2WG.Add(1)
	go func() {
		defer s.v2WG.Done()
		defer s.v2Checking.Store(false)
		timeout := s.v2FetchTimeout
		if timeout <= 0 {
			timeout = defaultV2FetchTimeout
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
		defer cancel()
		_ = s.checkV2(ctx)
	}()
}

func (s *Service) checkV2(ctx context.Context) error {
	if s.v2IndexURL == "" {
		return nil
	}
	cur, err := ParseVersion(s.current)
	if err != nil || cur.Stage == "" {
		return nil
	}

	// Step 1: Under v2Mu, load state, enforce cooldown, and snapshot cache/index.
	// Never hold s.mu or v2Mu across network I/O.
	s.v2Mu.Lock()
	if loadErr := s.loadV2Locked(ctx); loadErr != nil {
		s.v2Mu.Unlock()
		return loadErr
	}
	now := s.now()
	if !s.v2State.LastAttempt.IsZero() && now.Sub(s.v2State.LastAttempt) < time.Minute {
		if s.v2PersistenceFailed {
			_ = s.saveV2Locked(ctx)
		}
		s.v2Mu.Unlock()
		return nil
	}
	oldIndex := cloneV2Index(s.v2State.Index)
	cachedReleases := make(map[string]V2ReleaseBrief, len(s.v2State.Releases))
	for k, v := range s.v2State.Releases {
		cachedReleases[k] = *cloneV2ReleaseBrief(v)
	}
	indexURL := s.v2IndexURL
	releaseURLFn := s.v2ReleaseURL
	s.v2Mu.Unlock()

	// Step 2: Network I/O and validation completely lock-free.
	var (
		fetchedIndex   *V2Index
		fetchedRelease *V2ReleaseBrief
		discoverErr    error
	)
	rawIdx, err := s.fetchBytes(ctx, indexURL)
	if err != nil {
		discoverErr = err
	} else {
		idx, parseErr := parseV2Index(rawIdx)
		if parseErr != nil {
			discoverErr = parseErr
		} else if oldIndex != nil && idx.Revision < oldIndex.Revision {
			discoverErr = errors.New("stale v2 index revision")
		} else if oldIndex != nil && idx.Revision == oldIndex.Revision && !v2IndexEqualStable(oldIndex, &idx) {
			discoverErr = errors.New("conflicting v2 index revision")
		} else {
			fetchedIndex = &idx
			if target := idx.Channels["stable"]; target != nil {
				if existing, ok := cachedReleases[target.Version]; ok && strings.EqualFold(existing.ReleaseInfoSHA256, target.ReleaseInfoSHA256) {
					fetchedRelease = cloneV2ReleaseBrief(existing)
				} else {
					rawInfo, fetchErr := s.fetchBytes(ctx, releaseURLFn(target.ReleaseInfoPath))
					if fetchErr != nil {
						discoverErr = fetchErr
					} else {
						brief, briefErr := parseV2ReleaseBrief(rawInfo, target.Version, target.ReleaseInfoSHA256)
						if briefErr != nil {
							discoverErr = briefErr
						} else {
							fetchedRelease = &brief
						}
					}
				}
			}
		}
	}

	// Step 3: Re-acquire v2Mu to commit results atomically (re-verifying revision monotonicity).
	s.v2Mu.Lock()
	defer s.v2Mu.Unlock()
	if !s.v2Loaded {
		return errors.New("v2 feed state not loaded")
	}
	s.v2State.LastAttempt = now
	if discoverErr == nil && fetchedIndex != nil && s.v2State.Index != nil {
		if fetchedIndex.Revision < s.v2State.Index.Revision {
			discoverErr = errors.New("stale v2 index revision")
		} else if fetchedIndex.Revision == s.v2State.Index.Revision && !v2IndexEqualStable(s.v2State.Index, fetchedIndex) {
			discoverErr = errors.New("conflicting v2 index revision")
		}
	}
	if discoverErr != nil {
		s.v2State.LastError = discoverErr.Error()
	} else {
		s.v2State.Index = fetchedIndex
		if fetchedRelease != nil {
			s.v2State.Releases = map[string]V2ReleaseBrief{fetchedRelease.Version: *fetchedRelease}
		} else {
			s.v2State.Releases = map[string]V2ReleaseBrief{}
		}
		s.v2State.LastSuccess = s.now()
		s.v2State.LastError = ""
	}
	_ = s.saveV2Locked(ctx)
	return discoverErr
}

// ClaimV2Notification durably records an at-most-once notification claim only when
// the current stable release still matches expectedVersion.
func (s *Service) ClaimV2Notification(ctx context.Context, expectedVersion string) (*V2ReleaseBrief, error) {
	if !isV2StableVersion(expectedVersion) {
		return nil, ErrInvalidV2Version
	}
	s.v2Mu.Lock()
	defer s.v2Mu.Unlock()
	if err := s.loadV2Locked(ctx); err != nil {
		return nil, err
	}
	if s.v2State.Muted {
		return nil, nil
	}
	snap := s.v2SnapshotLocked()
	if snap.State != "available" || snap.Stale || snap.LastError != "" || snap.Release == nil {
		return nil, nil
	}
	tag := snap.Release.Version
	if tag != expectedVersion {
		return nil, nil
	}
	if slices.Contains(s.v2State.NotifiedVersions, tag) || slices.Contains(s.v2State.DismissedVersions, tag) {
		return nil, nil
	}
	prev := s.v2State.NotifiedVersions
	s.v2State.NotifiedVersions = appendTrackedVersion(prev, tag)
	if err := s.saveV2Locked(ctx); err != nil {
		s.v2State.NotifiedVersions = prev
		return nil, err
	}
	return cloneV2ReleaseBrief(*snap.Release), nil
}

// DismissV2Notification marks a previously claimed v2 release as dismissed.
// Unclaimed versions are ignored so dismissing an unseen tag cannot suppress future notices.
func (s *Service) DismissV2Notification(ctx context.Context, tag string) error {
	if !isV2StableVersion(tag) {
		return ErrInvalidV2Version
	}
	s.v2Mu.Lock()
	defer s.v2Mu.Unlock()
	if err := s.loadV2Locked(ctx); err != nil {
		return err
	}
	if !slices.Contains(s.v2State.NotifiedVersions, tag) {
		return nil
	}
	if slices.Contains(s.v2State.DismissedVersions, tag) {
		return nil
	}
	prevDismissed := s.v2State.DismissedVersions
	s.v2State.DismissedVersions = appendTrackedVersion(prevDismissed, tag)
	if err := s.saveV2Locked(ctx); err != nil {
		s.v2State.DismissedVersions = prevDismissed
		return err
	}
	return nil
}

func (s *Service) SetV2FeedMuted(ctx context.Context, muted bool) (*V2FeedStatus, error) {
	s.v2Mu.Lock()
	defer s.v2Mu.Unlock()
	if err := s.loadV2Locked(ctx); err != nil {
		return nil, err
	}
	old := s.v2State.Muted
	s.v2State.Muted = muted
	if err := s.saveV2Locked(ctx); err != nil {
		s.v2State.Muted = old
		return nil, err
	}
	return s.v2SnapshotLocked(), nil
}
