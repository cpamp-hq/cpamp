package updatecheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type v2MemoryStore struct {
	memoryStore
	v2Mu     sync.Mutex
	v2Data   []byte
	v2Fail   bool
	failRead bool
}

func (m *v2MemoryStore) LoadV2UpdateFeed(context.Context) ([]byte, error) {
	m.v2Mu.Lock()
	defer m.v2Mu.Unlock()
	if m.failRead {
		m.failRead = false
		return nil, errors.New("temporary read failure")
	}
	return append([]byte(nil), m.v2Data...), nil
}

func (m *v2MemoryStore) SaveV2UpdateFeed(_ context.Context, b []byte) error {
	m.v2Mu.Lock()
	defer m.v2Mu.Unlock()
	if m.v2Fail {
		return errors.New("v2 disk full")
	}
	m.v2Data = append([]byte(nil), b...)
	return nil
}

func v2ReleaseFixtureJSON(t *testing.T, tag, zhSummary, enSummary, guideURL string) ([]byte, string) {
	t.Helper()
	minCPA := "v8.1.29"
	payload := map[string]any{
		"schema_version": 2,
		"release": map[string]any{
			"version":       tag,
			"stage":         "stable",
			"source_commit": "0123456789012345678901234567890123456789",
		},
		"content": map[string]any{
			"summary": map[string]string{
				"zh": zhSummary,
				"en": enSummary,
			},
			"notes": map[string]string{
				"zh": V2Repository + "/blob/" + tag + "/docs/release-notes/" + tag + "-zh.md",
				"en": V2Repository + "/blob/" + tag + "/docs/release-notes/" + tag + "-en.md",
			},
		},
		"update": map[string]any{
			"breaking":                       true,
			"migration_required":             true,
			"minimum_direct_upgrade_version": "v1.14.10",
			"upgrade_guide_url":              guideURL,
		},
		"compatibility": map[string]any{
			"minimum_cpa_version": minCPA,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return raw, "sha256:" + hex.EncodeToString(sum[:])
}

func checkAndWaitV2(ctx context.Context, svc *Service) (Status, error) {
	if _, err := svc.Check(ctx); err != nil {
		return Status{}, err
	}
	svc.v2WG.Wait()
	return svc.Status(ctx)
}

func TestV2FeedPreGANullStableIsNoCandidate(t *testing.T) {
	ctx := context.Background()
	v1Info := fixture("v1.14.15")
	v1Idx := Index{
		SchemaVersion: 1,
		Revision:      1,
		GeneratedAt:   time.Now().UTC(),
		Channels:      map[string]*Target{"stable": {Version: "v1.14.15"}, "rc": {Version: "v1.14.15"}, "beta": {Version: "v1.14.15"}},
	}
	v2Idx := V2Index{
		SchemaVersion: 2,
		Revision:      5,
		GeneratedAt:   time.Now().UTC(),
		Channels:      map[string]*V2IndexTarget{"stable": nil},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/index":
			_ = json.NewEncoder(w).Encode(v1Idx)
		case "/v1/info":
			_ = json.NewEncoder(w).Encode(v1Info)
		case "/v2/index":
			_ = json.NewEncoder(w).Encode(v2Idx)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st := &v2MemoryStore{}
	svc := New(st, "v1.14.15", "test", false)
	svc.client = srv.Client()
	svc.indexURL = srv.URL + "/v1/index"
	svc.releaseURL = func(string) string { return srv.URL + "/v1/info" }
	svc.v2IndexURL = srv.URL + "/v2/index"
	svc.v2ReleaseURL = func(p string) string { return srv.URL + "/" + p }

	status, err := checkAndWaitV2(ctx, svc)
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if status.State != "up_to_date" || status.LastError != "" {
		t.Fatalf("unexpected v1 status: %+v", status)
	}
	if status.V2Feed == nil || status.V2Feed.State != "no_candidate" || status.V2Feed.LastError != "" || status.V2Feed.Release != nil {
		t.Fatalf("unexpected pre-GA v2 feed status: %+v", status.V2Feed)
	}
	notif, err := svc.ClaimV2Notification(ctx, "v2.0.0")
	if err != nil || notif != nil {
		t.Fatalf("expected nil pre-GA notification, got %+v err=%v", notif, err)
	}
}

func TestV2FeedTracksEachNewStableReleaseAndRespectsMuteAndIsolation(t *testing.T) {
	ctx := context.Background()
	clock := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	v1Info := fixture("v1.14.15")
	v1Idx := Index{
		SchemaVersion: 1,
		Revision:      1,
		GeneratedAt:   clock,
		Channels:      map[string]*Target{"stable": {Version: "v1.14.15"}, "rc": {Version: "v1.14.15"}, "beta": {Version: "v1.14.15"}},
	}

	v200Raw, v200Digest := v2ReleaseFixtureJSON(t, "v2.0.0", "v2.0.0 正式发布", "v2.0.0 GA released", "https://cpamp-docs.seakee.dev/operations/update.html")
	v201Raw, v201Digest := v2ReleaseFixtureJSON(t, "v2.0.1", "v2.0.1 修复并发问题", "v2.0.1 concurrency fixes", "https://cpamp-docs.seakee.dev/operations/update.html")
	v210Raw, v210Digest := v2ReleaseFixtureJSON(t, "v2.1.0", "v2.1.0 新增年度回顾", "v2.1.0 annual review", "https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md")

	var mu sync.Mutex
	currentV2Idx := V2Index{
		SchemaVersion: 2,
		Revision:      10,
		GeneratedAt:   clock,
		Channels: map[string]*V2IndexTarget{
			"stable": {
				Version:           "v2.0.0",
				SchemaVersion:     2,
				ReleaseInfoPath:   "releases/download/v2.0.0/release-info.json",
				ReleaseInfoSHA256: v200Digest,
			},
		},
	}
	v2Payloads := map[string][]byte{
		"/releases/download/v2.0.0/release-info.json": v200Raw,
		"/releases/download/v2.0.1/release-info.json": v201Raw,
		"/releases/download/v2.1.0/release-info.json": v210Raw,
	}
	var v2Downloads atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/index":
			_ = json.NewEncoder(w).Encode(v1Idx)
		case "/v1/info":
			_ = json.NewEncoder(w).Encode(v1Info)
		case "/v2/index":
			mu.Lock()
			idx := currentV2Idx
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(idx)
		default:
			if raw, ok := v2Payloads[r.URL.Path]; ok {
				v2Downloads.Add(1)
				_, _ = w.Write(raw)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st := &v2MemoryStore{}
	newSvc := func() *Service {
		svc := New(st, "v1.14.15", "test", false)
		svc.now = func() time.Time { return clock }
		svc.client = srv.Client()
		svc.indexURL = srv.URL + "/v1/index"
		svc.releaseURL = func(string) string { return srv.URL + "/v1/info" }
		svc.v2IndexURL = srv.URL + "/v2/index"
		svc.v2ReleaseURL = func(p string) string { return srv.URL + "/" + p }
		return svc
	}

	// 1. Initial check discovers v2.0.0 and claims once.
	svc := newSvc()
	status, err := checkAndWaitV2(ctx, svc)
	if err != nil {
		t.Fatalf("Check v2.0.0: %v", err)
	}
	if status.V2Feed == nil || status.V2Feed.State != "available" || status.V2Feed.Release == nil || status.V2Feed.Release.Version != "v2.0.0" {
		t.Fatalf("expected v2.0.0 feed, got %+v", status.V2Feed)
	}
	if status.V2Feed.Release.Summary["zh"] != "v2.0.0 正式发布" {
		t.Fatalf("unexpected summary: %+v", status.V2Feed.Release.Summary)
	}
	if v2Downloads.Load() != 1 {
		t.Fatalf("expected 1 v2 download, got %d", v2Downloads.Load())
	}

	notif, err := svc.ClaimV2Notification(ctx, "v2.0.0")
	if err != nil || notif == nil || notif.Version != "v2.0.0" {
		t.Fatalf("expected v2.0.0 claim, got %+v err=%v", notif, err)
	}
	if again, err := svc.ClaimV2Notification(ctx, "v2.0.0"); err != nil || again != nil {
		t.Fatalf("expected at-most-once claim for v2.0.0, got %+v err=%v", again, err)
	}
	if err := svc.DismissV2Notification(ctx, "v2.0.0"); err != nil {
		t.Fatalf("dismiss v2.0.0: %v", err)
	}

	// Verify 1.x notification store was never touched by v2 feed notifications.
	st.mu.Lock()
	v1ClaimCount := len(st.claims)
	st.mu.Unlock()
	if v1ClaimCount != 0 {
		t.Fatalf("v2 feed must not write to 1.x notification claims, got %d", v1ClaimCount)
	}

	// 2. Restarting service reloads persisted state; same revision reuses cached release and does not re-notify.
	clock = clock.Add(2 * time.Minute)
	svc = newSvc()
	if _, err := checkAndWaitV2(ctx, svc); err != nil {
		t.Fatalf("recheck after restart: %v", err)
	}
	if v2Downloads.Load() != 1 {
		t.Fatalf("expected cached v2.0.0 release, downloads=%d", v2Downloads.Load())
	}
	if again, err := svc.ClaimV2Notification(ctx, "v2.0.0"); err != nil || again != nil {
		t.Fatalf("expected no repeat claim after restart, got %+v err=%v", again, err)
	}

	// 3. Patch release v2.0.1 triggers a fresh notification (Option A: every new stable release).
	clock = clock.Add(2 * time.Minute)
	mu.Lock()
	currentV2Idx = V2Index{
		SchemaVersion: 2,
		Revision:      11,
		GeneratedAt:   clock,
		Channels: map[string]*V2IndexTarget{
			"stable": {
				Version:           "v2.0.1",
				SchemaVersion:     2,
				ReleaseInfoPath:   "releases/download/v2.0.1/release-info.json",
				ReleaseInfoSHA256: v201Digest,
			},
		},
	}
	mu.Unlock()
	status, err = checkAndWaitV2(ctx, svc)
	if err != nil || status.V2Feed.Release == nil || status.V2Feed.Release.Version != "v2.0.1" {
		t.Fatalf("expected v2.0.1 feed, got %+v err=%v", status.V2Feed, err)
	}
	if obsolete, err := svc.ClaimV2Notification(ctx, "v2.0.0"); err != nil || obsolete != nil {
		t.Fatalf("an obsolete claim must not consume v2.0.1: %+v %v", obsolete, err)
	}
	notif, err = svc.ClaimV2Notification(ctx, "v2.0.1")
	if err != nil || notif == nil || notif.Version != "v2.0.1" {
		t.Fatalf("expected v2.0.1 notification, got %+v err=%v", notif, err)
	}

	// 4. Muting suppresses popup notifications for v2.1.0 while still updating feed release details.
	mutedStatus, err := svc.SetV2FeedMuted(ctx, true)
	if err != nil || mutedStatus == nil || !mutedStatus.Muted {
		t.Fatalf("expected muted status, got %+v err=%v", mutedStatus, err)
	}
	clock = clock.Add(2 * time.Minute)
	mu.Lock()
	currentV2Idx = V2Index{
		SchemaVersion: 2,
		Revision:      12,
		GeneratedAt:   clock,
		Channels: map[string]*V2IndexTarget{
			"stable": {
				Version:           "v2.1.0",
				SchemaVersion:     2,
				ReleaseInfoPath:   "releases/download/v2.1.0/release-info.json",
				ReleaseInfoSHA256: v210Digest,
			},
		},
	}
	mu.Unlock()
	status, err = checkAndWaitV2(ctx, svc)
	if err != nil || status.V2Feed.Release == nil || status.V2Feed.Release.Version != "v2.1.0" {
		t.Fatalf("expected v2.1.0 feed even when muted, got %+v err=%v", status.V2Feed, err)
	}
	if notif, err = svc.ClaimV2Notification(ctx, "v2.1.0"); err != nil || notif != nil {
		t.Fatalf("expected suppressed claim while muted, got %+v err=%v", notif, err)
	}

	// 5. Unmuting allows claiming the unseen v2.1.0 release.
	unmutedStatus, err := svc.SetV2FeedMuted(ctx, false)
	if err != nil || unmutedStatus == nil || unmutedStatus.Muted {
		t.Fatalf("expected unmuted status, got %+v err=%v", unmutedStatus, err)
	}
	notif, err = svc.ClaimV2Notification(ctx, "v2.1.0")
	if err != nil || notif == nil || notif.Version != "v2.1.0" {
		t.Fatalf("expected v2.1.0 claim after unmute, got %+v err=%v", notif, err)
	}
}

func TestV2FeedValidationFailuresAreIsolatedFromV1Channel(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	v1Info := fixture("v1.14.15")
	v1Idx := Index{
		SchemaVersion: 1,
		Revision:      1,
		GeneratedAt:   now,
		Channels:      map[string]*Target{"stable": {Version: "v1.14.15"}, "rc": {Version: "v1.14.15"}, "beta": {Version: "v1.14.15"}},
	}
	badGuideRaw, badGuideDigest := v2ReleaseFixtureJSON(t, "v2.0.0", "摘要", "Summary", "https://evil.example/update")
	validRaw, _ := v2ReleaseFixtureJSON(t, "v2.0.0", "摘要", "Summary", "https://cpamp-docs.seakee.dev/operations/update.html")

	cases := []struct {
		name      string
		v2Idx     V2Index
		v2InfoRaw []byte
	}{
		{
			name: "rejects prerelease in stable channel",
			v2Idx: V2Index{
				SchemaVersion: 2,
				Revision:      1,
				GeneratedAt:   now,
				Channels: map[string]*V2IndexTarget{
					"stable": {
						Version:           "v2.0.0-rc.7",
						SchemaVersion:     2,
						ReleaseInfoPath:   "releases/download/v2.0.0-rc.7/release-info.json",
						ReleaseInfoSHA256: "sha256:" + hex.EncodeToString(make([]byte, 32)),
					},
				},
			},
		},
		{
			name: "rejects v1 version in v2 feed",
			v2Idx: V2Index{
				SchemaVersion: 2,
				Revision:      1,
				GeneratedAt:   now,
				Channels: map[string]*V2IndexTarget{
					"stable": {
						Version:           "v1.14.15",
						SchemaVersion:     2,
						ReleaseInfoPath:   "releases/download/v1.14.15/release-info.json",
						ReleaseInfoSHA256: "sha256:" + hex.EncodeToString(make([]byte, 32)),
					},
				},
			},
		},
		{
			name: "rejects sha256 mismatch",
			v2Idx: V2Index{
				SchemaVersion: 2,
				Revision:      1,
				GeneratedAt:   now,
				Channels: map[string]*V2IndexTarget{
					"stable": {
						Version:           "v2.0.0",
						SchemaVersion:     2,
						ReleaseInfoPath:   "releases/download/v2.0.0/release-info.json",
						ReleaseInfoSHA256: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
					},
				},
			},
			v2InfoRaw: validRaw,
		},
		{
			name: "rejects untrusted upgrade guide host",
			v2Idx: V2Index{
				SchemaVersion: 2,
				Revision:      1,
				GeneratedAt:   now,
				Channels: map[string]*V2IndexTarget{
					"stable": {
						Version:           "v2.0.0",
						SchemaVersion:     2,
						ReleaseInfoPath:   "releases/download/v2.0.0/release-info.json",
						ReleaseInfoSHA256: badGuideDigest,
					},
				},
			},
			v2InfoRaw: badGuideRaw,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/index":
					_ = json.NewEncoder(w).Encode(v1Idx)
				case "/v1/info":
					_ = json.NewEncoder(w).Encode(v1Info)
				case "/v2/index":
					_ = json.NewEncoder(w).Encode(tc.v2Idx)
				default:
					_, _ = w.Write(tc.v2InfoRaw)
				}
			}))
			defer srv.Close()

			st := &v2MemoryStore{}
			svc := New(st, "v1.14.15", "test", false)
			svc.client = srv.Client()
			svc.indexURL = srv.URL + "/v1/index"
			svc.releaseURL = func(string) string { return srv.URL + "/v1/info" }
			svc.v2IndexURL = srv.URL + "/v2/index"
			svc.v2ReleaseURL = func(p string) string { return srv.URL + "/" + p }

			status, err := checkAndWaitV2(ctx, svc)
			if err != nil {
				t.Fatalf("v1 check must remain unaffected: %v", err)
			}
			if status.State != "up_to_date" || status.LastError != "" {
				t.Fatalf("v1 status should stay clean, got %+v", status)
			}
			if status.V2Feed == nil || status.V2Feed.LastError == "" || status.V2Feed.Release != nil {
				t.Fatalf("expected isolated v2 error with nil release, got %+v", status.V2Feed)
			}
		})
	}
}

func TestV2FeedPersistenceFailureRollsBackInMemoryState(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	v1Info := fixture("v1.14.15")
	v1Idx := Index{
		SchemaVersion: 1,
		Revision:      1,
		GeneratedAt:   now,
		Channels:      map[string]*Target{"stable": {Version: "v1.14.15"}, "rc": {Version: "v1.14.15"}, "beta": {Version: "v1.14.15"}},
	}
	v2Raw, v2Digest := v2ReleaseFixtureJSON(t, "v2.0.0", "摘要", "Summary", "https://cpamp-docs.seakee.dev/operations/update.html")
	v2Idx := V2Index{
		SchemaVersion: 2,
		Revision:      1,
		GeneratedAt:   now,
		Channels: map[string]*V2IndexTarget{
			"stable": {
				Version:           "v2.0.0",
				SchemaVersion:     2,
				ReleaseInfoPath:   "releases/download/v2.0.0/release-info.json",
				ReleaseInfoSHA256: v2Digest,
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/index":
			_ = json.NewEncoder(w).Encode(v1Idx)
		case "/v1/info":
			_ = json.NewEncoder(w).Encode(v1Info)
		case "/v2/index":
			_ = json.NewEncoder(w).Encode(v2Idx)
		default:
			_, _ = w.Write(v2Raw)
		}
	}))
	defer srv.Close()

	st := &v2MemoryStore{}
	svc := New(st, "v1.14.15", "test", false)
	svc.client = srv.Client()
	svc.indexURL = srv.URL + "/v1/index"
	svc.releaseURL = func(string) string { return srv.URL + "/v1/info" }
	svc.v2IndexURL = srv.URL + "/v2/index"
	svc.v2ReleaseURL = func(p string) string { return srv.URL + "/" + p }

	if _, err := checkAndWaitV2(ctx, svc); err != nil {
		t.Fatalf("Check: %v", err)
	}

	// 1. SetV2FeedMuted failure rolls back muted=false and blocks claims while persistenceFailed is set.
	st.v2Fail = true
	if _, err := svc.SetV2FeedMuted(ctx, true); err == nil {
		t.Fatal("expected SetV2FeedMuted persistence error")
	}
	if notif, err := svc.ClaimV2Notification(ctx, "v2.0.0"); err != nil || notif != nil {
		t.Fatalf("expected nil claim while v2PersistenceFailed is set, got %+v err=%v", notif, err)
	}

	// Recover persistence flag and verify muted rolled back cleanly.
	st.v2Fail = false
	if stResp, err := svc.Status(ctx); err != nil || stResp.V2Feed.Muted {
		t.Fatalf("expected rolled back muted=false, got %+v err=%v", stResp.V2Feed, err)
	}
	if _, err := svc.SetV2FeedMuted(ctx, false); err != nil {
		t.Fatalf("recover save: %v", err)
	}

	// 2. ClaimV2Notification persistence failure rolls back NotifiedVersions so the release is not lost.
	st.v2Fail = true
	if _, err := svc.ClaimV2Notification(ctx, "v2.0.0"); err == nil {
		t.Fatal("expected ClaimV2Notification persistence error")
	}
	st.v2Fail = false
	if _, err := svc.SetV2FeedMuted(ctx, false); err != nil {
		t.Fatalf("clear persistence failure before retry: %v", err)
	}
	notif, err := svc.ClaimV2Notification(ctx, "v2.0.0")
	if err != nil || notif == nil || notif.Version != "v2.0.0" {
		t.Fatalf("expected v2.0.0 claim after rollback recovery, got %+v err=%v", notif, err)
	}
}

func TestV2FeedReadFailureDoesNotOverwriteSavedPreferences(t *testing.T) {
	ctx := t.Context()
	seed := []byte(`{"schema_version":1,"muted":true,"notified_versions":["v2.0.0"]}`)
	st := &v2MemoryStore{v2Data: seed, failRead: true}
	svc := New(st, "v1.14.15", "test", false)
	if _, err := svc.SetV2FeedMuted(ctx, false); err == nil {
		t.Fatal("accepted a mutation without reading persisted preferences")
	}
	data, err := st.LoadV2UpdateFeed(ctx)
	if err != nil || string(data) != string(seed) {
		t.Fatalf("seed changed after failed read: %s, %v", data, err)
	}
	status, err := svc.Status(ctx)
	if err != nil || !status.V2Feed.Muted || status.V2Feed.LastError != "" {
		t.Fatalf("did not recover saved mute preference: %+v, %v", status.V2Feed, err)
	}
}

func TestStalledV2RefreshDoesNotBlockLegacyCheckOrClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	st := &v2MemoryStore{}
	legacy, _, _ := testService(t, "v1.14.14", "v1.14.15", &st.memoryStore)
	entered, unblock := make(chan struct{}), make(chan struct{})
	v2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-unblock:
			_ = json.NewEncoder(w).Encode(V2Index{SchemaVersion: 2, Revision: 1, GeneratedAt: time.Now(), Channels: map[string]*V2IndexTarget{"stable": nil}})
		case <-r.Context().Done():
		}
	}))
	defer v2.Close()
	defer close(unblock)
	legacy.v2IndexURL = v2.URL
	legacy.v2FetchTimeout = 2 * time.Second
	result := make(chan error, 1)
	go func() {
		_, err := legacy.Check(ctx)
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("v2 refresh never started")
	}
	go func() {
		status, err := legacy.Status(ctx)
		if err != nil || status.State != "update_available" {
			result <- errors.New("legacy status unavailable during v2 refresh")
			return
		}
		info, err := legacy.Claim(ctx)
		if err != nil || info == nil || info.Release.Version != "v1.14.15" {
			result <- errors.New("legacy claim unavailable during v2 refresh")
			return
		}
		result <- nil
	}()
	deadline := time.After(time.Second)
	for range 2 {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("legacy check or claim blocked on v2 network")
		}
	}
}

func TestDismissV2NotificationRejectsInvalidVersion(t *testing.T) {
	st := &v2MemoryStore{}
	svc := New(st, "v1.14.15", "test", false)
	for _, bad := range []string{"", "v1.14.15", "v2.0.0-rc.1", "v3.0.0", "not-a-version"} {
		if err := svc.DismissV2Notification(context.Background(), bad); !errors.Is(err, ErrInvalidV2Version) {
			t.Fatalf("DismissV2Notification(%q) = %v, want ErrInvalidV2Version", bad, err)
		}
	}
}
