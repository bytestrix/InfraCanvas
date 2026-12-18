package webui

import (
	"io/fs"
	"testing"
)

func TestFSReturnsEmbeddedAssets(t *testing.T) {
	filesystem, err := FS()
	if err != nil {
		t.Fatalf("FS() error: %v", err)
	}
	if filesystem == nil {
		t.Fatal("FS() returned nil")
	}
	data, err := fs.ReadFile(filesystem, "index.html")
	if err != nil {
		t.Fatalf("embedded index.html unreadable: %v", err)
	}
	if len(data) == 0 {
		t.Error("embedded index.html is empty")
	}
}
