package monitoring

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func TestSessionDisplayComparesAgainstOtherKnownSessionsAndKeys(t *testing.T) {
	ctx := t.Context()
	in := newSessionInput(false, false)
	key := strings.Repeat("ab", 32)
	otherKey := strings.Repeat("7d", 32)
	rootID := "private-selected-root"
	otherID := "private-edge-only-session"
	id := func(digest, session string) usageeventrepo.SessionIdentity {
		return usageeventrepo.SessionIdentity{KeyDigest: digest, SessionID: session}
	}
	startMS := int64(1_772_510_400_000)
	for i, dimensions := range [...]struct{ model, provider string }{
		{otherID, "adjacent" + strings.ToUpper(otherID) + "suffix"},
		{"label" + strings.ToUpper(otherKey) + "suffix", "prefix" + key + "provider"},
		{"model-4-release", "provider-4"},
		{"ordinary-model", "codex"},
	} {
		if err := in.addEvent(usageeventrepo.SessionEvent{
			Identity: id(key, rootID), TimestampMS: startMS + int64(i),
			AnalyticsModel: dimensions.model, Provider: dimensions.provider,
		}, nil, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, identity := range []usageeventrepo.SessionIdentity{id(key, rootID), id(otherKey, otherID), id(key, "4")} {
		if err := in.addEdge(usageeventrepo.SessionEdge{Identity: identity}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := assembleSessionSnapshot(ctx, in, AnalyticsSessionWindow{FromMS: startMS, ToMS: startMS + 60_000}, 100, "recent", time.UTC, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.result.Rows) != 1 || !reflect.DeepEqual(snapshot.result.Rows[0].Models, []string{"ordinary-model"}) {
		t.Fatalf("unexpected list display dimensions: %+v", snapshot.result.Rows)
	}
	detail := snapshot.details[0]
	if len(detail.requests) != 4 || detail.requests[0].Model != "ordinary-model" || detail.requests[0].Provider != "codex" {
		t.Fatalf("unrelated model/provider label was lost: %+v", detail.requests)
	}
	for i, item := range detail.requests {
		if i != 0 && (item.Model != "" || item.Provider != "") {
			t.Fatalf("identity label reached the request projection: %+v", item)
		}
	}
	payload, err := json.Marshal([]any{snapshot.result, detail.composition, detail.requests})
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{key, otherKey, otherID, rootID} {
		if strings.Contains(strings.ToLower(string(payload)), private) {
			t.Fatal("private identity reached the list, composition, or request projection")
		}
	}
}

func TestSessionDisplayProjectionMemoizesBoundedSubstringProbes(t *testing.T) {
	in := newSessionInput(false, false)
	id := usageeventrepo.SessionIdentity{KeyDigest: strings.Repeat("ab", 32), SessionID: "private-session-id"}
	if err := in.addEdge(usageeventrepo.SessionEdge{Identity: id}); err != nil {
		t.Fatal(err)
	}
	projection := newSessionDisplayProjection(&in.graph, nil)
	projection.remaining = 1
	for range 2 {
		if label, err := projection.label("prefix" + id.SessionID + "suffix"); err != nil || label != "" {
			t.Fatalf("projected label = %q, error = %v", label, err)
		}
	}
	if _, err := projection.label("another" + id.SessionID + "suffix"); !errors.Is(err, ErrSessionQueryBudget) {
		t.Fatalf("exhausted substring budget returned %v", err)
	}
}

func TestAnalyticsSessionsBoundsCredentialLineageBeforeStoreAccess(t *testing.T) {
	values := func(prefix string, count int) []string {
		out := make([]string, count)
		for i := range out {
			out[i] = fmt.Sprintf("%s-%d", prefix, i)
		}
		return out
	}
	files, indices := values("file", 32), values("index", 16)
	providers := []string{"codex", "claude", " codex ", " "}
	atLimit := store.AnalyticsFilter{AuthFiles: files, AuthIndices: indices, Providers: providers}
	if !sessionLineageWithinBudget(atLimit) {
		t.Fatal("exactly 1024 distinct tuples were refused")
	}
	if !sessionLineageWithinBudget(store.AnalyticsFilter{AuthFiles: values("file", 256)}) {
		t.Fatal("file-only filtering does not expand lineage tuples")
	}
	if sessionLineageWithinBudget(store.AnalyticsFilter{AuthFiles: files, AuthIndices: values("index", 33)}) {
		t.Fatal("provider inference must still count one provider per file/index pair")
	}
	request := AnalyticsSessionsRequest{
		FromMS: new(int64(1_772_510_400_000)), ToMS: new(int64(1_772_510_401_000)),
		Filters: &Filters{AuthFiles: files, AuthIndices: indices, Providers: append(providers, "gemini")},
	}
	// No store is present: validation must return before loading a lineage graph.
	service := &Service{}
	if result, err := service.AnalyticsSessions(t.Context(), request); result != nil || !errors.Is(err, ErrSessionQueryBudget) {
		t.Fatalf("oversized tuple product returned result=%v error=%v", result, err)
	}
}
