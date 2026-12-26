// Package lineage decides which of two copies of an extension's settings is the
// newer one. Each distinct state of the settings gets a random version id, and
// every version remembers the ids it came from. A copy whose history contains
// the other's id was made from it, so it is newer whatever either clock says.
// Clocks only break the tie when both sides changed since they last agreed.
//
// The records are kept per profile in lineage.json in the config directory. The
// file holds ids, times and a hash, never settings.
package lineage

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// maxHistory bounds the ancestor list. Two copies further apart than this have
// no common ancestor on record and compare as Unrelated, which changes nothing
// on either side.
const maxHistory = 256

// Version identifies one state of one extension's settings.
type Version struct {
	ID          string   `json:"id"`
	Changed     int64    `json:"changed"`     // unix seconds: when this state was last written, as far as we can tell
	Fingerprint string   `json:"fingerprint"` // hash of the settings (store.Fingerprint)
	History     []string `json:"history,omitempty"`
}

// Relation says how a peer's copy stands to ours.
type Relation int

const (
	Unrelated Relation = iota // no common ancestor: the two have never been synced
	Same                      // the same settings
	Ours                      // ours is newer
	Theirs                    // theirs is newer
)

// Compare relates the peer's version to ours. diverged reports that both sides
// changed since they last agreed, so the later change won and the other is lost
// from the live settings.
func Compare(ours, theirs *Version) (rel Relation, diverged bool) {
	if ours == nil || theirs == nil || ours.ID == "" || theirs.ID == "" {
		return Unrelated, false
	}
	if ours.ID == theirs.ID || ours.Fingerprint == theirs.Fingerprint {
		return Same, false
	}
	weAreParent := slices.Contains(theirs.History, ours.ID)
	theyAreParent := slices.Contains(ours.History, theirs.ID)
	switch {
	case weAreParent && !theyAreParent:
		return Theirs, false
	case theyAreParent && !weAreParent:
		return Ours, false
	case !weAreParent && !slices.ContainsFunc(ours.History, func(id string) bool { return slices.Contains(theirs.History, id) }):
		return Unrelated, false
	}
	// Both peers run this same comparison, so an exact tie needs a rule that
	// gives both the same answer: the greater id wins.
	if theirs.Changed > ours.Changed || (theirs.Changed == ours.Changed && theirs.ID > ours.ID) {
		return Theirs, true
	}
	return Ours, true
}

// Record is what one profile remembers about one extension.
type Record struct {
	Version
	Synced int64 `json:"synced,omitempty"` // unix seconds: last time a peer and we were seen to agree
}

// Ledger holds the records of one Firefox profile. It is safe for concurrent use
// within a process.
type Ledger struct {
	path    string
	profile string
	now     func() time.Time
	mu      sync.Mutex
}

// Open returns the ledger for profileDir, stored in configDir. Nothing is read
// or written until it is used.
func Open(configDir, profileDir string) *Ledger {
	return &Ledger{path: filepath.Join(configDir, "lineage.json"), profile: filepath.Clean(profileDir), now: time.Now}
}

// Observe records the settings now on disk and returns their version. Settings
// that match the last record keep their version. Anything else is a change made
// here since, and becomes a new version descended from the last one, dated
// written (when the store was last written to).
func (l *Ledger) Observe(ext, fingerprint string, written time.Time) (*Version, error) {
	var out *Version
	err := l.update(ext, func(r *Record) (*Record, error) {
		if r != nil && r.Fingerprint == fingerprint {
			out = &r.Version
			return r, nil
		}
		changed := min(written.Unix(), l.now().Unix())
		next := &Record{}
		if r != nil {
			// Never date a change before the state it replaced: that state may have
			// come from a machine whose clock runs ahead.
			changed = max(changed, r.Changed+1)
			next.Synced = r.Synced
			next.History = extend(r.History, r.ID)
		}
		id, err := newID()
		if err != nil {
			return nil, err
		}
		next.ID, next.Changed, next.Fingerprint = id, changed, fingerprint
		out = &next.Version
		return next, nil
	})
	return out, err
}

// Adopt records that the peer's version now stands in this profile, replacing
// ours (nil if there was none). Our id joins the history, so any machine still
// holding our old copy will take this one.
func (l *Ledger) Adopt(ext string, theirs Version, ours *Version) error {
	return l.update(ext, func(*Record) (*Record, error) {
		if ours != nil {
			theirs.History = without(merge(theirs.History, append(slices.Clone(ours.History), ours.ID)), theirs.ID)
		}
		return &Record{Version: theirs, Synced: l.now().Unix()}, nil
	})
}

// Agree records that a peer holds the same settings as we do. The two copies may
// have got there separately and carry different ids, so ours remembers theirs:
// later changes on either side are then seen as descending from both.
func (l *Ledger) Agree(ext string, theirs Version) error {
	return l.update(ext, func(r *Record) (*Record, error) {
		if r == nil {
			return nil, nil
		}
		r.History = without(merge(r.History, append(slices.Clone(theirs.History), theirs.ID)), r.ID)
		r.Synced = l.now().Unix()
		return r, nil
	})
}

// Get returns the record for ext, or nil if there is none.
func (l *Ledger) Get(ext string) (*Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	all, err := l.load()
	if err != nil {
		return nil, err
	}
	return all[l.profile][ext], nil
}

type file map[string]map[string]*Record // profile dir -> extension id -> record

func (l *Ledger) load() (file, error) {
	b, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return file{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lineage: read: %w", err)
	}
	f := file{}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("lineage: %s is damaged (%w); delete it to start over, and the next sync will ask which copy to keep", l.path, err)
	}
	return f, nil
}

// update rewrites one record atomically.
func (l *Ledger) update(ext string, fn func(*Record) (*Record, error)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := l.load()
	if err != nil {
		return err
	}
	next, err := fn(f[l.profile][ext])
	if err != nil || next == nil {
		return err
	}
	if f[l.profile] == nil {
		f[l.profile] = map[string]*Record{}
	}
	f[l.profile][ext] = next
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return fmt.Errorf("lineage: mkdir: %w", err)
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("lineage: write: %w", err)
	}
	if err := os.Rename(tmp, l.path); err != nil {
		return fmt.Errorf("lineage: replace: %w", err)
	}
	return nil
}

// extend appends id to history, dropping the oldest entries past maxHistory.
func extend(history []string, id string) []string {
	return trim(append(without(slices.Clone(history), id), id))
}

// merge returns b's ids followed by a's, each once.
func merge(a, b []string) []string {
	out := slices.Clone(b)
	for _, id := range a {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return trim(out)
}

func trim(h []string) []string {
	if len(h) > maxHistory {
		h = h[len(h)-maxHistory:]
	}
	return h
}

func without(h []string, id string) []string {
	return slices.DeleteFunc(h, func(s string) bool { return s == id })
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
