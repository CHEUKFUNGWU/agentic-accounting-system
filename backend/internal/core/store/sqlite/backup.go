package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// Backup produces the BL-23 DB-and-evidence backup: VACUUM INTO writes a
// consistent, fully materialized snapshot (no -wal side files to lose) while
// the database is in use, and the attachments directory next to the ledger
// file is copied beside it. The reference's defect (backend/app/main.py) was
// the missing evidence half.
func (s *Store) Backup(ctx context.Context, targetDir string) (store.BackupReport, error) {
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return store.BackupReport{}, fmt.Errorf("sqlite: backup target: %w", err)
	}
	dbFile := filepath.Join(targetDir, filepath.Base(s.path))
	if !strings.HasSuffix(dbFile, ".db") {
		dbFile += ".db"
	}
	// VACUUM INTO a temporary name and rename it over the old backup only
	// once it is complete and synced, so a failed backup leaves the previous
	// one in place (REQ-0035 review P3-6). VACUUM INTO needs an autocommit
	// connection outside any transaction.
	tmpFile := dbFile + ".partial"
	_ = os.Remove(tmpFile)
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", strings.ReplaceAll(tmpFile, "'", "''"))); err != nil {
		_ = os.Remove(tmpFile)
		return store.BackupReport{}, fmt.Errorf("sqlite: VACUUM INTO: %w", err)
	}
	// The copy holds password hashes too (REQ-0035 review P2-28).
	if err := os.Chmod(tmpFile, 0o600); err != nil {
		_ = os.Remove(tmpFile)
		return store.BackupReport{}, fmt.Errorf("sqlite: backup mode: %w", err)
	}
	if err := syncFile(tmpFile); err != nil {
		_ = os.Remove(tmpFile)
		return store.BackupReport{}, fmt.Errorf("sqlite: backup sync: %w", err)
	}
	if err := os.Rename(tmpFile, dbFile); err != nil {
		_ = os.Remove(tmpFile)
		return store.BackupReport{}, fmt.Errorf("sqlite: backup rename: %w", err)
	}
	evidenceDir := filepath.Join(targetDir, "attachments")
	files, err := copyTree(s.evidenceDir, evidenceDir)
	if err != nil {
		return store.BackupReport{}, fmt.Errorf("sqlite: evidence copy: %w", err)
	}
	return store.BackupReport{DBFile: dbFile, EvidenceDir: evidenceDir, EvidenceFiles: files}, nil
}

// Restore materializes a backup and verifies it (the BL-23 restoration
// verification) before anything at the target changes (REQ-0035 review
// P2-12): the snapshot passes integrity_check, the database and evidence are
// copied into a staging directory beside the target, and the staged copy is
// verified there: every documents.stored_name must exist with its recorded
// sha256, and every entity's hash chain must verify. Only then does the
// staged database replace the target, the target's stale -wal and -shm
// files are removed, and the staged evidence replaces the target's. The
// database this Store has open is never a restore target.
func (s *Store) Restore(ctx context.Context, backup store.BackupRef, target store.RestoreTarget) (store.RestoreReport, error) {
	integrity, err := sqliteIntegrityCheck(backup.DBFile)
	if err != nil {
		return store.RestoreReport{}, err
	}
	if integrity != "ok" {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore: backup integrity_check reported %q", integrity)
	}
	if same, err := samePath(target.DBFile, s.path); err != nil {
		return store.RestoreReport{}, err
	} else if same {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore: the target is the database this store has open; restore into a closed database")
	}
	dir := filepath.Dir(target.DBFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore target: %w", err)
	}
	stage, err := os.MkdirTemp(dir, ".restore-stage-")
	if err != nil {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore stage: %w", err)
	}
	defer os.RemoveAll(stage)
	stagedDB := filepath.Join(stage, filepath.Base(target.DBFile))
	if err := copyFile(backup.DBFile, stagedDB); err != nil {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore db copy: %w", err)
	}
	stagedEvidence := filepath.Join(stage, "evidence")
	files, err := copyTree(backup.EvidenceDir, stagedEvidence)
	if err != nil {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore evidence copy: %w", err)
	}
	report := store.RestoreReport{EvidenceFiles: files}
	verified, err := verifyRestored(ctx, stagedDB, stagedEvidence)
	if err != nil {
		return store.RestoreReport{}, err
	}
	report.DocumentsVerified = verified
	if err := syncFile(stagedDB); err != nil {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore sync: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(target.DBFile + suffix); err != nil && !os.IsNotExist(err) {
			return store.RestoreReport{}, fmt.Errorf("sqlite: restore: remove stale %s: %w", suffix, err)
		}
	}
	if err := os.Rename(stagedDB, target.DBFile); err != nil {
		return store.RestoreReport{}, fmt.Errorf("sqlite: restore db replace: %w", err)
	}
	if err := replaceTree(stagedEvidence, target.EvidenceDir); err != nil {
		return report, fmt.Errorf("sqlite: restore evidence replace (the database was restored): %w", err)
	}
	return report, nil
}

// verifyRestored checks a staged database against its staged evidence and
// its own hash chains, and returns how many documents it verified.
func verifyRestored(ctx context.Context, dbFile, evidenceDir string) (int, error) {
	restored, err := Open(dbFile)
	if err != nil {
		return 0, fmt.Errorf("sqlite: restore verify open: %w", err)
	}
	defer restored.Close()
	rows, err := restored.QueryContext(ctx, `SELECT entity_code, stored_name, sha256 FROM documents
		WHERE stored_name <> ''`)
	if err != nil {
		return 0, fmt.Errorf("sqlite: restore verify: %w", err)
	}
	defer rows.Close()
	verified := 0
	for rows.Next() {
		var entityCode, storedName, wantSHA string
		if err := rows.Scan(&entityCode, &storedName, &wantSHA); err != nil {
			return 0, fmt.Errorf("sqlite: restore verify: %w", err)
		}
		if strings.ContainsAny(storedName, "/\\") || strings.HasPrefix(storedName, ".") {
			return 0, fmt.Errorf("sqlite: restore verify: document evidence %q escapes the evidence root", storedName)
		}
		path := filepath.Join(evidenceDir, entityCode, storedName)
		gotSHA, err := fileSHA256(path)
		if err != nil {
			return 0, fmt.Errorf("sqlite: restore verify: evidence missing for document %s: %w", entityCode, err)
		}
		if gotSHA != wantSHA {
			return 0, fmt.Errorf("sqlite: restore verify: evidence content mismatch for document %s (%s): sha256 %s, recorded %s",
				entityCode, storedName, gotSHA, wantSHA)
		}
		verified++
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("sqlite: restore verify: %w", err)
	}
	entities, err := restored.QueryContext(ctx, `SELECT entity_code FROM entities`)
	if err != nil {
		return 0, fmt.Errorf("sqlite: restore verify entities: %w", err)
	}
	var codes []string
	for entities.Next() {
		var code string
		if err := entities.Scan(&code); err != nil {
			entities.Close()
			return 0, fmt.Errorf("sqlite: restore verify entities: %w", err)
		}
		codes = append(codes, code)
	}
	entities.Close()
	staged := &Store{db: restored, path: dbFile, evidenceDir: evidenceDir}
	for _, code := range codes {
		chain, err := staged.VerifyChain(ctx, code)
		if err != nil {
			return 0, fmt.Errorf("sqlite: restore verify chain %s: %w", code, err)
		}
		if !chain.Valid {
			return 0, fmt.Errorf("sqlite: restore verify: hash chain of %s does not verify: %s", code, chain.Error)
		}
	}
	return verified, nil
}

// samePath reports whether two paths name the same file, when both exist.
func samePath(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("sqlite: restore target: %w", err)
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, nil
	}
	return os.SameFile(ai, bi), nil
}

// replaceTree moves a staged tree into place, keeping the old tree until the
// new one is in.
func replaceTree(staged, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	old := ""
	if _, err := os.Stat(dst); err == nil {
		old = dst + ".replaced"
		_ = os.RemoveAll(old)
		if err := os.Rename(dst, old); err != nil {
			return err
		}
	}
	if err := os.Rename(staged, dst); err != nil {
		// Across file systems: copy, then drop the staged tree.
		if _, cerr := copyTree(staged, dst); cerr != nil {
			if old != "" {
				_ = os.RemoveAll(dst)
				_ = os.Rename(old, dst)
			}
			return cerr
		}
	}
	if old != "" {
		return os.RemoveAll(old)
	}
	return nil
}

// syncFile flushes a file to stable storage.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// sqliteIntegrityCheck runs PRAGMA integrity_check on a database file
// without disturbing it (read-only open).
func sqliteIntegrityCheck(path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("sqlite: backup file missing: %w", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return "", fmt.Errorf("sqlite: backup open: %w", err)
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil {
		return "", fmt.Errorf("sqlite: backup integrity_check: %w", err)
	}
	return integrity, nil
}

// copyTree copies dir into dst recursively and returns the file count. An
// absent source directory copies as an empty one (a fresh ledger has no
// evidence yet).
func copyTree(src, dst string) (int, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		if os.IsNotExist(err) {
			if err := os.MkdirAll(dst, 0o700); err != nil {
				return 0, err
			}
			return 0, nil
		}
		return 0, err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return 0, err
	}
	count := 0
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		if e.IsDir() {
			n, err := copyTree(s, d)
			if err != nil {
				return 0, err
			}
			count += n
			continue
		}
		if !e.Type().IsRegular() {
			continue
		}
		if err := copyFile(s, d); err != nil {
			return 0, err
		}
		count++
	}
	return count, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".restore-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

// fileSHA256 hashes a file's bytes — the restore verification compares the
// restored evidence content against the documents table's recorded digest.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
