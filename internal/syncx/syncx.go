package syncx

import (
	"bytes"
	"fmt"
	"os"

	"github.com/justinstimatze/gusset/internal/chunk"
	"github.com/justinstimatze/gusset/internal/crypto"
	"github.com/justinstimatze/gusset/internal/store"

	"github.com/restic/chunker"
)

// Export snapshots an extension's store, packs it deterministically, and chunks
// it into a signed manifest plus the deduplicated, encrypted store entries to
// ship. The plaintext snapshot is removed before returning (local hygiene —
// docs/transport-and-security.md §7). stamp dates the manifest from the
// snapshot, so the caller can look at what was captured first.
func Export(b *store.Firefox, extID, workDir string, k *crypto.Keys, pol chunker.Pol, stamp func(*store.Snapshot) (int64, error)) (*chunk.Manifest, map[string][]byte, error) {
	snap, err := b.Snapshot(extID, workDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(snap.Dir) }()

	createdAt, err := stamp(snap)
	if err != nil {
		return nil, nil, err
	}
	packed, err := Pack(snap.Dir)
	if err != nil {
		return nil, nil, err
	}
	return chunk.Split(bytes.NewReader(packed), k, pol, chunk.Meta{
		Extension: snap.Meta.ExtensionID,
		Browser:   snap.Meta.Browser,
		CreatedAt: createdAt,
	})
}

// Fetch reconstructs a packed snapshot from a manifest (getting chunks via get)
// and unpacks it into a fresh directory under workDir, ready for store.Apply.
// The caller removes the directory.
func Fetch(m *chunk.Manifest, k *crypto.Keys, get func(address string) ([]byte, error), workDir string) (string, error) {
	blob, err := chunk.Reconstruct(m, k, get)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(workDir, "gusset-import-")
	if err != nil {
		return "", err
	}
	if err := Unpack(blob, dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	// Apply writes to whichever extension the snapshot names, so it has to be the
	// one this manifest was accepted for.
	ext, err := store.SnapshotExtension(dir)
	if err == nil && ext != m.Extension {
		err = fmt.Errorf("syncx: refusing a snapshot of %q sent as %q", ext, m.Extension)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}
