// Package backup keeps the settings a sync replaced, so that any overwrite can
// be undone with `gusset restore`. A backup is an ordinary store snapshot, held
// unencrypted on the machine it came from, like the Firefox profile itself.
package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Keep is how many backups are kept per extension and profile.
const Keep = 5

const stamp = "20060102-150405.000"

// Dir holds the backups of one Firefox profile.
type Dir struct{ root string }

// Open returns the backup directory for profileDir under configDir.
func Open(configDir, profileDir string) Dir {
	sum := sha256.Sum256([]byte(filepath.Clean(profileDir)))
	return Dir{filepath.Join(configDir, "backups", hex.EncodeToString(sum[:6]))}
}

// Entry is one kept backup.
type Entry struct {
	Name string // its time, in UTC; what `gusset restore` takes
	Time time.Time
	Path string // a snapshot directory, ready for store.Apply
}

func (d Dir) ext(ext string) (string, error) {
	name := url.PathEscape(ext)
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("backup: bad extension id %q", ext)
	}
	return filepath.Join(d.root, name), nil
}

// Save copies the snapshot in snapDir and returns its entry. The copy appears
// under its final name only once complete. Call Prune afterwards.
func (d Dir) Save(ext, snapDir string, now time.Time) (Entry, error) {
	dir, err := d.ext(ext)
	if err != nil {
		return Entry{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Entry{}, fmt.Errorf("backup: %w", err)
	}
	tmp, err := os.MkdirTemp(dir, ".partial-")
	if err != nil {
		return Entry{}, fmt.Errorf("backup: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.CopyFS(filepath.Join(tmp, "s"), os.DirFS(snapDir)); err != nil {
		return Entry{}, fmt.Errorf("backup: %w", err)
	}
	for ; ; now = now.Add(time.Millisecond) {
		e := Entry{Name: now.UTC().Format(stamp), Time: now}
		e.Path = filepath.Join(dir, e.Name)
		if _, err := os.Stat(e.Path); err == nil {
			continue // two in the same millisecond
		}
		if err := os.Rename(filepath.Join(tmp, "s"), e.Path); err != nil {
			return Entry{}, fmt.Errorf("backup: %w", err)
		}
		return e, nil
	}
}

// List returns the backups of ext, newest first.
func (d Dir) List(ext string) ([]Entry, error) {
	dir, err := d.ext(ext)
	if err != nil {
		return nil, err
	}
	des, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	var out []Entry
	for _, de := range des {
		if t, err := time.Parse(stamp, de.Name()); err == nil && de.IsDir() {
			out = append(out, Entry{de.Name(), t, filepath.Join(dir, de.Name())})
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return b.Time.Compare(a.Time) })
	return out, nil
}

// Extensions returns the ids that have backups.
func (d Dir) Extensions() ([]string, error) {
	des, err := os.ReadDir(d.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	var out []string
	for _, de := range des {
		if id, err := url.PathUnescape(de.Name()); err == nil && de.IsDir() {
			out = append(out, id)
		}
	}
	return out, nil
}

// Prune deletes all but the newest Keep backups of ext.
func (d Dir) Prune(ext string) error {
	all, err := d.List(ext)
	if err != nil {
		return err
	}
	for _, e := range all[min(Keep, len(all)):] {
		if err := os.RemoveAll(e.Path); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	}
	return nil
}
