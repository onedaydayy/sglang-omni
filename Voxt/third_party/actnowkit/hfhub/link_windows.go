//go:build windows

package hfhub

import (
	"io"
	"os"
	"path/filepath"
)

// linkBlobFile links the snapshot entry to its blob: a symlink when the
// system allows it, else a hard link, else a copy. An entry that already is
// the blob (a hard link left by an earlier download, which Readlink does not
// see) is kept: copying onto it would truncate the blob that every app's
// entries share, and Windows keeps it when a model server has it open, so
// removing it first can fail. The copy goes to a new temporary file renamed
// into place, so a failure leaves the entry, never an empty blob.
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
	if cur, err := os.Stat(link); err == nil && os.SameFile(cur, info) {
		return nil
	}
	out, err := os.CreateTemp(filepath.Dir(link), filepath.Base(link)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := out.Name()
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, link)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
