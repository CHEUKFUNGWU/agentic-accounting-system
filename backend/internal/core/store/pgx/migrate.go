package pgx

import (
	"context"
	"fmt"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/migrations"
	"github.com/pressly/goose/v3"
)

// Migrate applies the embedded goose set, adopting an existing Python-created
// database exactly as backend/migrations/README.md documents (shape
// detection + version stamping; see the sqlite adapter's Migrate for the
// documented stamp-vs-UpTo deviation, same end state).
// migrateLockID is the advisory lock that serializes Migrate across
// processes (REQ-0035 review P3-4). It differs from goose's own default lock
// ID, which Migrate does not take.
const migrateLockID = int64(0x4141535f4d494752) // "AAS_MIGR"

func (s *Store) Migrate(ctx context.Context) error {
	// Two processes opening one database migrate one at a time: the shape
	// probe, the adoption stamp and goose's Up all run under one session
	// advisory lock held on a dedicated connection.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pgx: migrate conn: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrateLockID); err != nil {
		return fmt.Errorf("pgx: migrate lock: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, migrateLockID)
	}()
	return s.migrateLocked(ctx)
}

func (s *Store) migrateLocked(ctx context.Context) error {
	pgFS, err := migrations.PostgresFS()
	if err != nil {
		return fmt.Errorf("pgx: migration FS: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, s.db, pgFS)
	if err != nil {
		return fmt.Errorf("pgx: goose provider: %w", err)
	}

	hasEntities, err := s.tableExists(ctx, "entities")
	if err != nil {
		return err
	}
	hasGoose, err := s.tableExists(ctx, "goose_db_version")
	if err != nil {
		return err
	}

	switch {
	case !hasEntities:
		if _, err := provider.Up(ctx); err != nil {
			return fmt.Errorf("pgx: migrate: %w", err)
		}
		return nil
	case hasGoose:
		if _, err := provider.Up(ctx); err != nil {
			return fmt.Errorf("pgx: migrate: %w", err)
		}
		return nil
	}

	version, ok, err := s.detectShape(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("pgx: database shape matches no known checkpoint; " +
			"open it once with the frozen Python backend (init_db) so it reaches " +
			"the current shape, then let the store adopt it")
	}
	if err := s.stamp(ctx, version); err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("pgx: migrate after adoption: %w", err)
	}
	return nil
}

// detectShape maps the database's shape to the goose version it is at, per
// the README's checkpoints (oldest shape first).
func (s *Store) detectShape(ctx context.Context) (version int, ok bool, err error) {
	// The 0006 columns probe FIRST: a database that carries the voucher
	// fields but not revision (the b7d198c era, 2026-10-17..21 —
	// _ensure_columns' wanted list added voucher_no..proposal_json before
	// revision existed) matches NO clean checkpoint, whichever older shape it
	// also resembles. Stamping it at any version ≤ 5 makes 0006's bare ADD
	// COLUMN fail on the duplicates, and the stamp wedges every later open on
	// that goose error. Refuse per the README instead.
	hasRevision, err := s.columnExists(ctx, "journal_entries", "revision")
	if err != nil {
		return 0, false, err
	}
	if !hasRevision {
		hasVoucherNo, err := s.columnExists(ctx, "journal_entries", "voucher_no")
		if err != nil {
			return 0, false, err
		}
		if hasVoucherNo {
			return 0, false, nil
		}
	}
	hasETB, err := s.tableExists(ctx, "etb_accounts")
	if err != nil {
		return 0, false, err
	}
	hasTB, err := s.tableExists(ctx, "trial_balance_accounts")
	if err != nil {
		return 0, false, err
	}
	if hasETB && !hasTB {
		return 1, true, nil
	}
	if hasTB {
		hasWPRef, err := s.columnExists(ctx, "trial_balance_accounts", "wp_ref")
		if err != nil {
			return 0, false, err
		}
		if hasWPRef {
			return 2, true, nil
		}
	}
	hasPackStatus, err := s.columnExists(ctx, "entities", "pack_status")
	if err != nil {
		return 0, false, err
	}
	if hasPackStatus {
		return 3, true, nil
	}
	if !hasRevision {
		return 5, true, nil
	}
	return 6, true, nil
}

// stamp creates goose_db_version with the README's PostgreSQL DDL and records
// versions 0..version as applied.
func (s *Store) stamp(ctx context.Context, version int) error {
	create := `CREATE TABLE goose_db_version (
		id SERIAL PRIMARY KEY,
		version_id INTEGER NOT NULL,
		is_applied BOOLEAN NOT NULL,
		tstamp TIMESTAMP NOT NULL DEFAULT now()
	)`
	values := make([]string, 0, version+1)
	values = append(values, "(0, true)")
	for v := 1; v <= version; v++ {
		values = append(values, fmt.Sprintf("(%d, true)", v))
	}
	insert := `INSERT INTO goose_db_version (version_id, is_applied) VALUES ` + strings.Join(values, ", ")
	// The version table and its rows are one transaction (REQ-0035 review
	// P3-4): a failure between them can no longer leave an empty version
	// table that wedges every later open.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pgx: stamp begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, create); err != nil {
		return fmt.Errorf("pgx: stamp version table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, insert); err != nil {
		return fmt.Errorf("pgx: stamp versions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("pgx: stamp commit: %w", err)
	}
	return nil
}

func (s *Store) tableExists(ctx context.Context, name string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = $1`, name).Scan(&n); err != nil {
		return false, fmt.Errorf("pgx: tableExists(%s): %w", name, err)
	}
	return n > 0, nil
}

func (s *Store) columnExists(ctx context.Context, table, column string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`,
		table, column).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("pgx: columnExists(%s.%s): %w", table, column, err)
	}
	return n > 0, nil
}
