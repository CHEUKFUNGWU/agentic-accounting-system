package sqlite

import (
	"context"
	"fmt"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/posting"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/domain/voucher"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend-go/internal/core/store"
)

// SeedMigrationJournal inserts a bootstrap migration voucher as a POSTED row
// and writes its projected journal lines, without consuming a chain block.
// The frozen Python reference writes these rows directly in _write_migration_voucher
// (via repo.save_journal + write_lines_for_entry); seeding the Go store through
// the normal posting path would stamp hashes and numbers that the reference
// never stamps, breaking the frozen schema contract.
func (s *Store) SeedMigrationJournal(ctx context.Context, entry voucher.Snapshot, at string) error {
	doc, err := store.JournalDocFromSnapshot(entry)
	if err != nil {
		return fmt.Errorf("sqlite: migration journal doc: %w", err)
	}
	journal, err := posting.ParseJournal(entry)
	if err != nil {
		return fmt.Errorf("sqlite: migration journal parse: %w", err)
	}
	period := ""
	if doc.Period.Set && !doc.Period.Null {
		period = doc.Period.Value
	}
	layer := "OPERATIONAL"
	if doc.EntryLayer.Set && !doc.EntryLayer.Null && doc.EntryLayer.Value != "" {
		layer = doc.EntryLayer.Value
	}
	return withWrite(ctx, s, func(tx *writeTx) error {
		if err := insertJournal(tx, doc, at); err != nil {
			return err
		}
		chart, err := loadChartTx(tx, doc.EntityCode)
		if err != nil {
			return err
		}
		rows, err := posting.ProjectRows(journal, chart, period, layer)
		if err != nil {
			return err
		}
		return writeLines(tx, doc.JournalID, rows, at)
	})
}
