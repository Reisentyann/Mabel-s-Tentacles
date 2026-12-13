package manager

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckStorage(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "new-data")
	mgr := New(nil, dir, nil, nil, DownloadConfig{})
	if err := mgr.CheckStorage(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("probe left files behind: %v, %v", entries, err)
	}

	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr = New(nil, file, nil, nil, DownloadConfig{})
	if err := mgr.CheckStorage(); err == nil {
		t.Fatal("storage check accepted a file as the storage directory")
	}
}
