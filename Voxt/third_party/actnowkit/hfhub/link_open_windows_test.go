//go:build windows

package hfhub

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// TestRelinkKeepsAnOpenSharedBlob: on Windows a snapshot entry is usually a
// hard link to its blob (no symlink privilege). Linking an existing snapshot
// again while another process has the entry open without delete sharing
// (os.Open, Python's open, C's fopen) must leave the blob whole: the entry
// cannot be removed then, and copying onto it would truncate the blob that
// every app's entries share.
func TestRelinkKeepsAnOpenSharedBlob(t *testing.T) {
	repo := t.TempDir()
	commit := "abc"
	snap := filepath.Join(repo, "snapshots", commit)
	if err := os.MkdirAll(filepath.Join(repo, "blobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(snap, 0o755); err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(repo, "blobs", "deadbeef")
	content := []byte("model weights shared by the family's apps")
	if err := os.WriteFile(blob, content, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(snap, "model.safetensors")
	if err := os.Link(blob, link); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	// A reader that shares read and write but not delete, as os.Open does.
	path, err := windows.UTF16PtrFromString(link)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)

	files := []remoteFile{{File: File{Path: "model.safetensors"}, blob: "deadbeef"}}
	err = linkSnapshot(repo, commit, files)
	got, _ := os.ReadFile(blob)
	if !bytes.Equal(got, content) {
		t.Fatalf("linkSnapshot (err %v) left the shared blob at %d bytes, want %d", err, len(got), len(content))
	}
	if entry, _ := os.ReadFile(link); !bytes.Equal(entry, content) {
		t.Fatalf("the snapshot entry reads %q, want the blob's content", entry)
	}
}

// TestRelinkLeavesNeighbourFiles: the copy fallback writes a new temporary
// file, so a file already next to the entry under any name, here a second
// shared blob's hard link, is left as it was.
func TestRelinkLeavesNeighbourFiles(t *testing.T) {
	dir := t.TempDir()
	blob := filepath.Join(dir, "blob")
	other := filepath.Join(dir, "other-blob")
	if err := os.WriteFile(blob, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("second blob"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "model.safetensors")
	if err := os.Link(other, link+".incomplete"); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := os.WriteFile(link, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := linkBlobFile("does-not-resolve", link, blob); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(other); string(got) != "second blob" {
		t.Fatalf("the neighbouring blob reads %q", got)
	}
	if got, _ := os.ReadFile(link); string(got) != "first" {
		t.Fatalf("the entry reads %q, want the blob's content", got)
	}
}
