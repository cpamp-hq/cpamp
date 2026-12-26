package monitoring

import (
	"context"
	"testing"
	"time"

	lineage "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/credentiallineage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func TestHistoryAutolinkMergedCountsRevokeAndRescan(t *testing.T) {
	db, sqlDB := openMonitoringTestStoreWithSQL(t)
	ctx := context.Background()
	cut := time.Now().UnixMilli() - 30000
	c := lineageFixtureCredential{"antigravity", "sample.json", "abcd000000000001", "sample.json", "abcd000000000002", "test@example.org", ""}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := sqlDB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into upgrade_operations(id,stage,domains_done,source_kind,source_version,source_fingerprint_before,source_fingerprint_after,backup_manifest_sha256,created_at_ms,updated_at_ms) values(1,'complete','["source_copy"]','upgraded-legacy','v1.14.14','before','after','manifest',?,?)`, cut, cut+50)
	exec(`update upgrade_operations set domains_done='["source_copy","cpa_config"]',verification='{"targetMode":"managed","sourceFingerprint":"after","domains":["source_copy","cpa_config"],"observedAtMs":1750000000020}' where id=1`)
	exec(`insert into gateway_credential_identities(id,revision,lifecycle,created_at_ms,updated_at_ms) values('credential',1,'active',?,?)`, cut, cut)
	exec(`insert into gateway_credential_source_bindings(credential_id,runtime_identity,source_auth_id,auth_index,provider,physical_name,account_snapshot,first_seen_at_ms,last_seen_at_ms) values('credential','managed',?,?,'antigravity',?,?,?,?)`, c.newFile, c.newIndex, c.newFile, c.account, cut+1, cut+1)
	events := []usage.Event{c.event("before1", cut-200, true), c.event("before2", cut-100, true), c.event("after", cut+200, false)}
	for i := range events {
		events[i].AuthType = "oauth"
	}
	if _, err := db.InsertEvents(ctx, events); err != nil {
		t.Fatal(err)
	}
	monitor := New(db)
	assertCalls := func(want int64) {
		t.Helper()
		out, err := monitor.AccountHistory(ctx, AccountHistoryRequest{Accounts: []AccountHistoryTarget{c.history()}, CatchUp: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Items) != 1 || out.Items[0].TotalRequests != want || out.Items[0].TotalTokens != 100*want {
			t.Fatalf("wrong history: %+v; want %d calls", out.Items, want)
		}
	}
	assertCalls(1)
	s := lineage.New(db.CredentialLineage, nil)
	scan := func() {
		t.Helper()
		for range 8 {
			more, err := s.HistoryStep(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				return
			}
		}
		t.Fatal("scan did not settle")
	}
	decide := func(want, action string) {
		t.Helper()
		status, err := s.HistoryStatus(ctx)
		if err != nil || len(status.Items) != 1 || status.Items[0].State != want {
			t.Fatalf("%+v: %v", status, err)
		}
		item := status.Items[0]
		if err := s.HistoryAction(ctx, action, item.ID, item.Revision); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	assertCalls(3)
	decide("auto_linked", "revoke")
	assertCalls(1)
	if err := s.HistoryAction(ctx, "rescan", "", 0); err != nil {
		t.Fatal(err)
	}
	scan()
	assertCalls(1)
	decide("revoked", "confirm")
	assertCalls(3)
	var raw, explicit int
	if err := sqlDB.QueryRow(`select count(*),(select count(*) from upgrade_credential_lineage_links) from usage_events`).Scan(&raw, &explicit); err != nil || raw != 3 || explicit != 0 {
		t.Fatalf("raw=%d explicit=%d err=%v", raw, explicit, err)
	}
}
