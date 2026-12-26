package lineage

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	d "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/credentiallineage"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/credentiallineage"
	svc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/credentiallineage"
)

func writeHistoryUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: cpamp lineage history [--db-path PATH | --target DIR] [--json] [--revoke ID --revision N]")
	fmt.Fprintln(w, "List masked history-only decisions read-only. Stop Manager Server before revoking a decision.")
}

func runHistory(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("lineage history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { writeHistoryUsage(stderr) }
	path := fs.String("db-path", "", "Manager SQLite database")
	target := fs.String("target", "", "v2 data directory")
	id := fs.String("revoke", "", "revoke a history-only decision")
	rev := fs.Int64("revision", 0, "revision returned by history")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	revoke := flagWasSet(fs, "revoke")
	if fs.NArg() != 0 || revoke != flagWasSet(fs, "revision") || (revoke && (strings.TrimSpace(*id) == "" || *rev <= 0)) {
		return fmt.Errorf("%w: use --revoke ID with --revision N", ErrUsage)
	}
	dbPath, err := resolveDBTarget(fs, *path, *target)
	if err != nil {
		return err
	}
	if revoke {
		err := withWritableDB(ctx, dbPath, "lineage history", func(db *sql.DB, _ string) error {
			return svc.New(repo.New(db), nil).HistoryAction(ctx, "revoke", *id, *rev)
		})
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, map[string]bool{"ok": true})
		}
		_, err = fmt.Fprintln(stdout, "History association revoked.")
		return err
	}
	var status d.HistoryStatus
	if err := withReadOnlyDB(ctx, dbPath, func(db *sql.DB) error {
		if err := validateV2ManagerDB(ctx, db, dbPath); err != nil {
			return err
		}
		var err error
		status, err = svc.New(repo.New(db), nil).HistoryStatus(ctx)
		return err
	}); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(stdout, status)
	}
	fmt.Fprintln(stdout, "History scan:", status.State)
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tREVISION\tPROVIDER\tACCOUNT\tOLD / NEW CALLS\tSTATE\tREASON")
	for _, i := range status.Items {
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%d / %d\t%s\t%s\n", i.ID, i.Revision, i.Provider, i.Account, i.OldCalls, i.NewCalls, i.State, i.Reason)
	}
	return w.Flush()
}
