//go:build windows

package hfhub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hehehai/actnowkit/models"
	"golang.org/x/sys/windows"
)

// copyRepo is a hub with one repo whose snapshot exists: config.json is
// linked, model.safetensors is not (or is stale), and the weights blob
// holds content.
type copyRepo struct {
	hub, snap, blob string
	content         []byte
	files           []remoteFile
}

const copyRepoName = "qa/copy-model"

var copyCommit = strings.Repeat("c", 40)

func newCopyRepo(t *testing.T) *copyRepo {
	t.Helper()
	hub := t.TempDir()
	repoDir := RepoDir(hub, copyRepoName)
	blobs := filepath.Join(repoDir, "blobs")
	snap := filepath.Join(repoDir, "snapshots", copyCommit)
	for _, d := range []string{blobs, snap} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &copyRepo{hub: hub, snap: snap, content: bytes.Repeat([]byte("weights shared by the family "), 1000)}
	addBlob := func(data []byte) string {
		sum := sha256.Sum256(data)
		name := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(blobs, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	cfg := addBlob([]byte(`{"model_type":"qa"}`))
	weights := addBlob(r.content)
	r.blob = filepath.Join(blobs, weights)
	if err := os.Link(filepath.Join(blobs, cfg), filepath.Join(snap, "config.json")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	r.files = []remoteFile{
		{File: File{Path: "config.json", Size: int64(len(`{"model_type":"qa"}`))}, blob: cfg},
		{File: File{Path: "model.safetensors", Size: int64(len(r.content))}, blob: weights},
	}
	return r
}

func (r *copyRepo) path(name string) string { return filepath.Join(r.snap, name) }

func (r *copyRepo) write(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(r.path(name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r *copyRepo) state() models.State {
	c := models.Claim{Repo: copyRepoName, Revision: copyCommit, Sizes: map[string]int64{}}
	for _, f := range r.files {
		c.Files = append(c.Files, f.Path)
		c.Sizes[f.Path] = f.Size
	}
	return models.Check(r.hub, c).State
}

// checkWhole fails unless the blob and the entry both hold the weights.
func (r *copyRepo) checkWhole(t *testing.T) {
	t.Helper()
	if got, _ := os.ReadFile(r.blob); !bytes.Equal(got, r.content) {
		t.Fatalf("the shared blob holds %d bytes, want its %d", len(got), len(r.content))
	}
	if got, _ := os.ReadFile(r.path("model.safetensors")); !bytes.Equal(got, r.content) {
		t.Fatalf("the entry holds %d bytes, want the blob's %d", len(got), len(r.content))
	}
}

// holdOpen opens path as a reader that does not share delete (os.Open,
// Python's open, C's fopen), until the returned function closes it.
func holdOpen(t *testing.T, path string) func() {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	close := func() {
		if !closed {
			closed = true
			windows.CloseHandle(h)
		}
	}
	t.Cleanup(close)
	return close
}

// TestRelinkRemovesAbandonedCopies: a copy whose process was killed leaves
// its temporary file in the snapshot, part of the weights (killed while
// copying) or all of them (killed before the rename), one per kill. The
// model reads as not installed until it goes; linking the snapshot again
// (a download) removes them all and leaves the blob as it was.
func TestRelinkRemovesAbandonedCopies(t *testing.T) {
	r := newCopyRepo(t)
	r.write(t, ".model.safetensors.tmp-123", r.content[:len(r.content)/3])
	r.write(t, ".model.safetensors.tmp-4294967295", r.content)
	r.write(t, ".MODEL.SAFETENSORS.tmp-7", r.content[:10]) // an earlier revision's spelling
	if st := r.state(); st == models.Installed {
		t.Fatalf("with partial copies left the model reads %v", st)
	}
	if err := linkSnapshot(filepath.Dir(filepath.Dir(r.snap)), copyCommit, r.files); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(r.snap, ".*"))
	if len(left) > 0 {
		t.Fatalf("left %q", left)
	}
	r.checkWhole(t)
	if st := r.state(); st != models.Installed {
		t.Fatalf("after linking again the model reads %v, want installed", st)
	}
}

// TestRelinkLeavesFilesThatAreNotItsCopies: only ".<entry>.tmp-<digits>",
// as os.CreateTemp names linkBlobFile's copies, beside its entry, is
// removed: never a file the snapshot lists, a directory, another name or
// another tool's temporary file. A removed copy that was a hard link to
// another blob leaves that blob whole.
func TestRelinkLeavesFilesThatAreNotItsCopies(t *testing.T) {
	r := newCopyRepo(t)
	other := filepath.Join(filepath.Dir(r.blob), "other-blob")
	if err := os.WriteFile(other, []byte("another model's weights"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, r.path(".model.safetensors.tmp-8")); err != nil {
		t.Fatal(err)
	}
	// A repo file named like a copy: listed, so it stays (and is linked).
	r.files = append(r.files, remoteFile{File: File{Path: ".config.json.tmp-1", Size: r.files[0].Size}, blob: r.files[0].blob})
	r.write(t, ".config.json.tmp-1", []byte(`{"model_type":"qa"}`))
	if err := removeAbandonedCopies(r.snap, r.files); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.path(".config.json.tmp-1")); err != nil {
		t.Fatalf("a file the snapshot lists went: %v", err)
	}
	keep := []string{
		"model.safetensors.123.tmp",          // another naming
		"model.safetensors.tmp-5",            // no leading dot
		".model.safetensors.tmp-",            // no digits
		".model.safetensors.tmp-12a",         // not digits
		".model.safetensors.tmp-12345678901", // more than a uint32
		".model.safetensors.tmp-1.part",      // more after the digits
		".notes.txt.tmp-3",                   // not beside an entry of the snapshot
		".model.safetensors[1].tmp-4",        // a pattern character, another name
		"model.safetensors.incomplete",       // huggingface_hub's spelling
	}
	for _, name := range keep {
		r.write(t, name, []byte(name))
	}
	if err := os.Mkdir(r.path(".model.safetensors.tmp-9"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := linkSnapshot(filepath.Dir(filepath.Dir(r.snap)), copyCommit, r.files); err != nil {
		t.Fatal(err)
	}
	r.checkWhole(t)
	for _, name := range keep {
		if got, err := os.ReadFile(r.path(name)); err != nil || string(got) != name {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if fi, err := os.Stat(r.path(".model.safetensors.tmp-9")); err != nil || !fi.IsDir() {
		t.Errorf("the directory went: %v", err)
	}
	if got, err := os.ReadFile(r.path(".config.json.tmp-1")); err != nil || !strings.Contains(string(got), "model_type") {
		t.Errorf("the listed file: %q %v", got, err)
	}
	if _, err := os.Stat(r.path(".model.safetensors.tmp-8")); err == nil {
		t.Error("the copy linked to another blob stayed")
	}
	if got, _ := os.ReadFile(other); string(got) != "another model's weights" {
		t.Errorf("the other blob reads %q", got)
	}
}

// TestRelinkReportsACopyItCannotRemove: an abandoned copy that another
// process holds open cannot be removed; linking fails with that error
// instead of succeeding with the model still not installed, and nothing
// else changes.
func TestRelinkReportsACopyItCannotRemove(t *testing.T) {
	r := newCopyRepo(t)
	stray := r.path(".model.safetensors.tmp-77")
	r.write(t, ".model.safetensors.tmp-77", r.content[:100])
	holdOpen(t, stray)
	err := linkSnapshot(filepath.Dir(filepath.Dir(r.snap)), copyCommit, r.files)
	if err == nil || !strings.Contains(err.Error(), ".model.safetensors.tmp-77") {
		t.Fatalf("err = %v, want the copy's removal error", err)
	}
	if got, _ := os.ReadFile(r.blob); !bytes.Equal(got, r.content) {
		t.Fatal("the blob changed")
	}
}

// TestRelinkWaitsForAShortHold: a stale entry held open for a moment (an
// antivirus scan) is replaced once it is let go: the rename is retried
// (renameFile).
func TestRelinkWaitsForAShortHold(t *testing.T) {
	r := newCopyRepo(t)
	r.write(t, "model.safetensors", []byte("stale bytes of an older copy"))
	release := holdOpen(t, r.path("model.safetensors"))
	time.AfterFunc(150*time.Millisecond, release)
	if err := linkSnapshot(filepath.Dir(filepath.Dir(r.snap)), copyCommit, r.files); err != nil {
		t.Fatal(err)
	}
	r.checkWhole(t)
	if left, _ := filepath.Glob(r.path(".*.tmp-*")); len(left) > 0 {
		t.Fatalf("left %q", left)
	}
}

// TestRelinkKeepsAStaleEntryHeldOpen: while a reader keeps a stale entry
// open the rename fails; linking reports it, removes its own copy and
// leaves the entry and the blob as they were.
func TestRelinkKeepsAStaleEntryHeldOpen(t *testing.T) {
	r := newCopyRepo(t)
	stale := []byte("stale bytes of an older copy")
	r.write(t, "model.safetensors", stale)
	holdOpen(t, r.path("model.safetensors"))
	if err := linkSnapshot(filepath.Dir(filepath.Dir(r.snap)), copyCommit, r.files); err == nil {
		t.Fatal("linking succeeded under an open reader")
	}
	if got, _ := os.ReadFile(r.path("model.safetensors")); !bytes.Equal(got, stale) {
		t.Fatalf("the entry reads %q", got)
	}
	if got, _ := os.ReadFile(r.blob); !bytes.Equal(got, r.content) {
		t.Fatal("the blob changed")
	}
	if left, _ := filepath.Glob(r.path(".*.tmp-*")); len(left) > 0 {
		t.Fatalf("left %q", left)
	}
}

// TestRelinkKeepsAHeldCopyOfTheBlob: an entry that is a plain copy of the
// blob (huggingface_hub without symlinks, a volume without hard links) and
// that a reader holds open stays as it is: it holds the right bytes, and it
// could not be replaced while held.
func TestRelinkKeepsAHeldCopyOfTheBlob(t *testing.T) {
	r := newCopyRepo(t)
	r.write(t, "model.safetensors", r.content)
	holdOpen(t, r.path("model.safetensors"))
	if err := linkSnapshot(filepath.Dir(filepath.Dir(r.snap)), copyCommit, r.files); err != nil {
		t.Fatal(err)
	}
	r.checkWhole(t)
	if left, _ := filepath.Glob(r.path(".*.tmp-*")); len(left) > 0 {
		t.Fatalf("left %q", left)
	}
}

// TestCopyNamesAreTheTemporaryFiles: the names os.CreateTemp gives the
// copies are the ones removeAbandonedCopies takes for them.
func TestCopyNamesAreTheTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	for range 50 {
		f, err := os.CreateTemp(dir, ".model.safetensors.tmp-*")
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if name := filepath.Base(f.Name()); !isCopyOf(name, []string{"model.safetensors"}) {
			t.Fatalf("%s is not taken for a copy", name)
		}
	}
}
