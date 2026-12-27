package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// REQ-0035 review P2-28: the database, its evidence directory and its
// backups are readable by the owner only.
func TestReviewP228FilesAreOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aas.db")
	st, err := New(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	mode := func(p string) os.FileMode {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if m := mode(path); m != 0o600 {
		t.Errorf("database mode = %o, want 600", m)
	}
	if m := mode(filepath.Join(dir, "attachments")); m != 0o700 {
		t.Errorf("evidence directory mode = %o, want 700", m)
	}
	report, err := st.Backup(context.Background(), filepath.Join(dir, "backup"))
	if err != nil {
		t.Fatal(err)
	}
	if m := mode(report.DBFile); m != 0o600 {
		t.Errorf("backup mode = %o, want 600", m)
	}
}
