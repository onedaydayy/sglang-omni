//go:build windows

package hfhub

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// linkBlobFile links the snapshot entry to its blob: a symlink when the
// system allows it, else a hard link, else a copy. An entry that already is
// the blob (a hard link left by an earlier download, which Readlink does not
// see) is kept: copying onto it would truncate the blob that every app's
// entries share, and Windows keeps it when another process has it open
// without delete sharing, so removing it first can fail. The copy goes to a
// new temporary file ".<name>.tmp-<digits>" (the family's naming, see
// writeAtomic) renamed into place, so a failure never leaves a partial
// entry or an empty blob; one left by a killed process is removed by the
// next link (removeAbandonedCopies). An entry that a reader holds open but
// that already holds the blob's bytes (a plain copy: huggingface_hub
// without symlinks, a volume without hard links) is kept too: it could not
// be replaced while held.
func linkBlobFile(target, link, blob string) error {
	if err := os.Symlink(target, link); err == nil {
		return nil
	}
	if err := os.Link(blob, link); err == nil {
		return nil
	}
	in, err := os.Open(blob)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if cur, err := os.Stat(link); err == nil && (os.SameFile(cur, info) || cur.Mode().IsRegular() && cur.Size() == info.Size() && sameBytes(link, in)) {
		return nil
	}
	out, err := os.CreateTemp(filepath.Dir(link), "."+filepath.Base(link)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = renameFile(tmp, link)
	}
	if err != nil {
		removeFile(tmp)
	}
	return err
}

// sameBytes says whether the file at path holds what blob holds (blob's
// read position is left as it was).
func sameBytes(path string, blob *os.File) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	a, b := make([]byte, 1<<20), make([]byte, 1<<20)
	for off := int64(0); ; off += int64(len(a)) {
		n, errA := f.ReadAt(a, off)
		m, errB := blob.ReadAt(b, off)
		if n != m || !bytes.Equal(a[:n], b[:m]) {
			return false
		}
		if errA == io.EOF && errB == io.EOF {
			return true
		}
		if errA != nil || errB != nil {
			return false
		}
	}
}

// removeAbandonedCopies removes, from an existing snapshot, the temporary
// files linkBlobFile's copy leaves when its process is killed or crashes
// mid-copy: a partial one makes models.Check count the model as not
// installed. It removes only a regular file named ".<name>.tmp-<digits>"
// beside an entry <name> of files (case aside, as on NTFS), and never a
// file that files lists. The caller holds the repo lock exclusively, and
// inside a snapshot only linkBlobFile writes such names, under that lock
// (writeAtomic's go to refs and blobs), so none belongs to a copy still
// under way. A file it cannot remove is an error: the snapshot
// would read as not installed after a link that succeeded.
func removeAbandonedCopies(snap string, files []remoteFile) error {
	names := map[string][]string{} // directory → names of its entries
	listed := map[string]bool{}    // lower-cased paths of the entries
	for _, f := range files {
		p := filepath.Join(snap, filepath.FromSlash(f.Path))
		names[filepath.Dir(p)] = append(names[filepath.Dir(p)], filepath.Base(p))
		listed[strings.ToLower(p)] = true
	}
	for dir, entries := range names {
		des, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, de := range des {
			p := filepath.Join(dir, de.Name())
			if !de.Type().IsRegular() || listed[strings.ToLower(p)] || !isCopyOf(de.Name(), entries) {
				continue
			}
			if err := removeFile(p); err != nil {
				return err
			}
		}
	}
	return nil
}

// isCopyOf says whether name is ".<entry>.tmp-<digits>" for one of entries,
// as os.CreateTemp names linkBlobFile's copies (the digits of a uint32).
func isCopyOf(name string, entries []string) bool {
	i := strings.LastIndex(name, ".tmp-")
	if !strings.HasPrefix(name, ".") || i < 1 {
		return false
	}
	digits := name[i+len(".tmp-"):]
	if digits == "" || len(digits) > 10 || strings.Trim(digits, "0123456789") != "" {
		return false
	}
	for _, e := range entries {
		if strings.EqualFold(name[1:i], e) {
			return true
		}
	}
	return false
}

// removeFile retries while an antivirus scan holds the file, as renameFile.
func removeFile(path string) error {
	for attempt := 0; ; attempt++ {
		err := os.Remove(path)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if attempt == 99 {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
}
