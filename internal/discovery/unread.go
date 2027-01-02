package discovery

import (
	"errors"
	"io/fs"
	"os"
	"slices"

	"github.com/peasant-labs/peasant/internal/ingest"
)

// watchedFiles is the file system a scan reads through. It remembers every folder
// that is there and could not be listed: an adapter goes on without it, so the
// sessions in it are missing from the list and nothing else would say so.
type watchedFiles struct {
	*ingest.OSFileSystem
	unread []string
}

// watchFolders returns the file system to read through, and what it remembered.
// One that is not the computer's own is returned as it is.
func watchFolders(files ingest.FileSystem) (ingest.FileSystem, func() []string) {
	own, ok := files.(*ingest.OSFileSystem)
	if !ok {
		return files, func() []string { return nil }
	}
	watched := &watchedFiles{OSFileSystem: own}
	return watched, func() []string {
		slices.Sort(watched.unread)
		return slices.Compact(watched.unread)
	}
}

func (w *watchedFiles) ReadDir(path string) ([]os.DirEntry, error) {
	entries, err := w.OSFileSystem.ReadDir(path)
	w.note(path, err)
	return entries, err
}

func (w *watchedFiles) WalkDir(root string, visit fs.WalkDirFunc) error {
	return w.OSFileSystem.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		w.note(path, err)
		return visit(path, entry, err)
	})
}

func (w *watchedFiles) note(path string, err error) {
	if errors.Is(err, fs.ErrPermission) {
		w.unread = append(w.unread, path)
	}
}
