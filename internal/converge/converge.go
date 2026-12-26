// Package converge is the reconcile layer that `gusset sync` runs: it builds
// this device's offer (the catalog of allowlisted extensions plus their
// encrypted chunks) and pulls a peer's newer extensions over an authenticated
// transport connection, applying them locally. It is the seam that ties store +
// chunk + crypto + syncx + lineage + backup + transport together, kept free of
// policy and discovery (the command supplies an allow predicate and the
// connection) so it stays unit-testable over an in-memory pipe.
package converge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/justinstimatze/gusset/internal/backup"
	"github.com/justinstimatze/gusset/internal/chunk"
	"github.com/justinstimatze/gusset/internal/crypto"
	"github.com/justinstimatze/gusset/internal/lineage"
	"github.com/justinstimatze/gusset/internal/store"
	"github.com/justinstimatze/gusset/internal/syncx"
	"github.com/justinstimatze/gusset/internal/transport"

	"github.com/restic/chunker"
)

// Offered is one extension in a catalog: its manifest, plus the version that
// says where it stands relative to other copies. The version sits beside the
// signed manifest, not inside it, so that a gusset from before v0.2.0 can still
// verify the manifest; the connection the catalog travels over is authenticated
// either way. Such a gusset sends no version.
type Offered struct {
	*chunk.Manifest
	Lineage *lineage.Version `json:"lineage,omitempty"`
}

// Catalog is a device's advertised offer: the latest version per extension. It
// is the opaque blob carried by transport's opOffer (marshaled as JSON here;
// transport never inspects it).
type Catalog map[string]Offered

// Local is this device's side of a sync.
type Local struct {
	Store   *store.Firefox
	Ledger  *lineage.Ledger
	Backups backup.Dir
	Keys    *crypto.Keys
	Pol     chunker.Pol
	WorkDir string // scratch space for snapshots
}

// observe returns the version of a snapshot just taken from the local store.
func (l Local) observe(snap *store.Snapshot) (*lineage.Version, error) {
	fp, err := store.Fingerprint(snap.Dir)
	if err != nil {
		return nil, err
	}
	return l.Ledger.Observe(snap.Meta.ExtensionID, fp, snap.Written)
}

// BuildOffer snapshots and exports each extension in extIDs, returning a
// transport.StaticSource (the union of every export's encrypted chunks plus the
// JSON catalog to advertise). An export failure for one extension fails the
// whole offer — a partial offer would silently drop an allowlisted extension,
// violating §6.
func (l Local) BuildOffer(extIDs []string) (transport.StaticSource, error) {
	chunks := make(map[string][]byte)
	cat := make(Catalog, len(extIDs))
	for _, ext := range extIDs {
		var ver *lineage.Version
		m, cs, err := syncx.Export(l.Store, ext, l.WorkDir, l.Keys, l.Pol, func(snap *store.Snapshot) (int64, error) {
			v, err := l.observe(snap)
			if err != nil {
				return 0, err
			}
			ver = v
			return v.Changed, nil
		})
		if errors.Is(err, store.ErrNoStore) {
			// Installed but no storage.local yet (e.g. freshly installed): nothing
			// to offer, but this machine can still receive it from a peer. Skip.
			continue
		}
		if err != nil {
			return transport.StaticSource{}, fmt.Errorf("converge: export %s: %w", ext, err)
		}
		for a, c := range cs {
			chunks[a] = c
		}
		cat[ext] = Offered{m, ver}
	}
	blob, err := json.Marshal(cat)
	if err != nil {
		return transport.StaticSource{}, fmt.Errorf("converge: marshal catalog: %w", err)
	}
	return transport.StaticSource{Chunks: chunks, OfferBlob: blob}, nil
}

// Action is the outcome of reconciling one extension against a peer.
type Action string

const (
	Applied    Action = "applied"     // took the peer's version
	InSync     Action = "in-sync"     // both hold the same settings
	LocalNewer Action = "local-newer" // ours is newer; nothing to pull
	Blocked    Action = "blocked"     // peer offers it but it is not allowlisted locally
	Locked     Action = "locked"      // the peer's is newer but Firefox is running
	Conflict   Action = "conflict"    // the two were never synced and differ; the user must choose
	Failed     Action = "error"       // pull or apply failed; local state untouched
)

// Outcome reports what happened for one extension during a Pull.
type Outcome struct {
	Extension string
	Action    Action
	Detail    string
	// Backup names the copy of our settings that an Applied outcome replaced;
	// empty when there was nothing to replace.
	Backup string
}

// Pull fetches the peer's catalog over client and, for each extension the peer
// offers that is allowlisted locally, takes the peer's copy if it is newer than
// ours. lineage.Compare decides that: a copy descended from the other wins, and
// when both changed since they last agreed, the later change does. Two copies
// that were never synced are left alone and reported as a Conflict, because
// nothing can tell an established setup from a fresh install's defaults. An
// extension with no settings here yet has nothing to lose and takes the peer's.
//
// Whatever an apply replaces is backed up first; if that fails, nothing is
// applied. It returns one Outcome per extension the peer offered; an error is
// returned only for a protocol-level failure (a bad/absent offer), not for
// per-extension failures, so one bad extension does not abort the rest.
//
// force takes the peer's copy whichever is newer. It is the seed/clone
// primitive, "make this machine match the peer", and the answer to a Conflict.
func (l Local) Pull(client *transport.Client, allow func(extID string) bool, force bool) ([]Outcome, error) {
	blob, err := client.Offer()
	if err != nil {
		return nil, fmt.Errorf("converge: fetch peer offer: %w", err)
	}
	peer := Catalog{}
	if len(blob) > 0 {
		if err := json.Unmarshal(blob, &peer); err != nil {
			return nil, fmt.Errorf("converge: unmarshal peer offer: %w", err)
		}
	}

	outcomes := make([]Outcome, 0, len(peer))
	for ext, theirs := range peer {
		o := Outcome{Action: Blocked, Detail: "not allowlisted locally"}
		if allow(ext) {
			if o, err = l.pullOne(client, ext, theirs, force); err != nil {
				o = Outcome{Action: Failed, Detail: err.Error()}
			}
		}
		o.Extension = ext
		outcomes = append(outcomes, o)
	}
	return outcomes, nil
}

func (l Local) pullOne(client *transport.Client, ext string, theirs Offered, force bool) (Outcome, error) {
	if theirs.Manifest == nil || theirs.Extension != ext {
		return Outcome{}, fmt.Errorf("the peer's offer for %s is malformed", ext)
	}
	// Look at our copy now, not when the run started: under --watch that can be
	// hours ago, and an edit made since must not be overwritten unseen. This
	// snapshot is also the backup.
	var ours *lineage.Version
	snap, err := l.Store.Snapshot(ext, l.WorkDir)
	switch {
	case errors.Is(err, store.ErrNoStore):
	case err != nil:
		return Outcome{}, err
	default:
		defer func() { _ = os.RemoveAll(snap.Dir) }()
		if ours, err = l.observe(snap); err != nil {
			return Outcome{}, err
		}
	}

	detail := ""
	if ours != nil && theirs.Lineage == nil && !force {
		return Outcome{Action: Conflict, Detail: "the other machine runs a gusset older than v0.2.0, which can't tell whose settings are newer; update it"}, nil
	}
	if ours != nil && theirs.Lineage != nil {
		rel, diverged := lineage.Compare(ours, theirs.Lineage)
		switch {
		case rel == lineage.Same:
			return Outcome{Action: InSync}, l.Ledger.Agree(ext, *theirs.Lineage)
		case force:
		case rel == lineage.Unrelated:
			return Outcome{Action: Conflict, Detail: "these machines have different settings and have never synced; run `gusset sync --force --once` on the one to overwrite"}, nil
		case rel == lineage.Ours && diverged:
			return Outcome{Action: LocalNewer, Detail: "both machines changed; this one changed last"}, nil
		case rel == lineage.Ours:
			return Outcome{Action: LocalNewer}, nil
		case diverged:
			detail = "both machines changed; the other one changed last"
		}
	}

	if l.Store.Locked() {
		return Outcome{Action: Locked, Detail: "Firefox is running on this machine"}, nil
	}
	dir, err := syncx.Fetch(theirs.Manifest, l.Keys, client.Get, l.WorkDir)
	if err != nil {
		return Outcome{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	name, err := l.replace(ext, snap, dir)
	if errors.Is(err, store.ErrProfileLocked) {
		return Outcome{Action: Locked, Detail: "Firefox is running on this machine"}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	if theirs.Lineage != nil {
		v := *theirs.Lineage
		// Record what was actually written, not what the peer said it sent.
		if v.Fingerprint, err = store.Fingerprint(dir); err != nil {
			return Outcome{}, fmt.Errorf("applied, but couldn't record it: %w", err)
		}
		if err := l.Ledger.Adopt(ext, v, ours); err != nil {
			return Outcome{}, fmt.Errorf("applied, but couldn't record it: %w", err)
		}
	}
	return Outcome{Action: Applied, Detail: detail, Backup: name}, nil
}

// replace applies the snapshot in dir over ext's store, first keeping current (a
// snapshot of that store, or nil if it has none) as a backup. It returns the
// backup's name.
func (l Local) replace(ext string, current *store.Snapshot, dir string) (string, error) {
	name := ""
	if current != nil {
		e, err := l.Backups.Save(ext, current.Dir, time.Now())
		if err != nil {
			return "", fmt.Errorf("couldn't back up the current settings, so nothing was changed: %w", err)
		}
		name = e.Name
	}
	if err := l.Store.Apply(dir); err != nil {
		return "", err
	}
	return name, l.Backups.Prune(ext)
}

// Restore puts a backup back, keeping what it replaces as a new backup, whose
// name it returns. The next sync sees restored settings as a change made here,
// so they reach the other machines instead of being overwritten again.
func (l Local) Restore(ext string, from backup.Entry) (string, error) {
	if l.Store.Locked() {
		return "", store.ErrProfileLocked
	}
	snap, err := l.Store.Snapshot(ext, l.WorkDir)
	if errors.Is(err, store.ErrNoStore) {
		return l.replace(ext, nil, from.Path)
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(snap.Dir) }()
	// Record the settings being replaced, so the restored ones descend from them.
	if _, err := l.observe(snap); err != nil {
		return "", err
	}
	return l.replace(ext, snap, from.Path)
}
