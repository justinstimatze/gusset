package converge

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/justinstimatze/gusset/internal/backup"
	"github.com/justinstimatze/gusset/internal/store"
	"github.com/justinstimatze/gusset/internal/storetest"
	"github.com/justinstimatze/gusset/internal/transport"
)

// box is one machine with a synthetic profile. No Firefox is needed.
type box struct {
	t       *testing.T
	uuid    string
	profile string
	l       Local
}

func newBox(t *testing.T, uuid string, settings map[string]string, at int64) *box {
	k, pol := keysAndPoly(t)
	p := storetest.Profile(t, uBOID, uuid)
	b := &box{t, uuid, p, local(t, store.NewFirefox(p), k, pol)}
	if settings != nil {
		b.write(settings, at)
	}
	return b
}

func (b *box) write(settings map[string]string, at int64) {
	storetest.Write(b.t, b.profile, b.uuid, settings, time.Unix(at, 0))
}

func (b *box) offer() transport.StaticSource {
	b.t.Helper()
	o, err := b.l.BuildOffer([]string{uBOID})
	if err != nil {
		b.t.Fatal(err)
	}
	return o
}

func (b *box) pullOffer(o transport.StaticSource, force bool) Outcome {
	b.t.Helper()
	out, err := b.l.Pull(servePipe(b.t, o), func(string) bool { return true }, force)
	if err != nil || len(out) != 1 {
		b.t.Fatalf("pull: %+v, %v", out, err)
	}
	return out[0]
}

func (b *box) pull(from *box, force bool, want Action) Outcome {
	b.t.Helper()
	o := b.pullOffer(from.offer(), force)
	if o.Action != want {
		b.t.Fatalf("outcome = %+v, want %s", o, want)
	}
	return o
}

func (b *box) holds(want map[string]string) {
	b.t.Helper()
	if got := storetest.Read(b.t, b.profile, b.uuid); !maps.Equal(got, want) {
		b.t.Fatalf("settings = %v, want %v", got, want)
	}
}

const (
	uuid1 = "11111111-bbbb-2222-cccc-333344445555"
	uuid2 = "22222222-bbbb-2222-cccc-333344445555"
)

func rules(s string) map[string]string {
	return map[string]string{"user-filters": s, "cache/list": strings.Repeat(s, 200)}
}

// The first sync of a new machine without --force, its extension installed
// after the established one was last edited, must not touch either.
func TestFirstSyncNeedsAChoice(t *testing.T) {
	good := newBox(t, uuid1, rules("good"), 1000)
	fresh := newBox(t, uuid2, rules("defaults"), 2000)
	for range 2 {
		good.pull(fresh, false, Conflict)
		fresh.pull(good, false, Conflict)
	}
	good.holds(rules("good"))
	fresh.holds(rules("defaults"))

	o := fresh.pull(good, true, Applied)
	fresh.holds(rules("good"))
	if o.Backup == "" {
		t.Fatal("no backup of what --force replaced")
	}
	good.pull(fresh, false, InSync)
}

func TestNothingHereYetTakesThePeers(t *testing.T) {
	good := newBox(t, uuid1, rules("good"), 1000)
	empty := newBox(t, uuid2, nil, 0)
	if o := empty.pull(good, false, Applied); o.Backup != "" {
		t.Fatalf("backed up nothing as %q", o.Backup)
	}
	empty.holds(rules("good"))
}

// The case that lost data: edited last, synced first.
func TestEditedMachineWinsWhateverTheOrder(t *testing.T) {
	a, b := newBox(t, uuid1, rules("v1"), 1000), newBox(t, uuid2, nil, 0)
	b.pull(a, false, Applied)
	a.write(rules("v2"), 3000)
	// b only refreshed its caches, later.
	busy := rules("v1")
	busy["cache/list"] = "refreshed"
	b.write(busy, 4000)

	offA, offB := a.offer(), b.offer() // a starts first, b last
	if o := a.pullOffer(offB, false); o.Action != LocalNewer {
		t.Fatalf("a<-b: %+v", o)
	}
	if o := b.pullOffer(offA, false); o.Action != Applied {
		t.Fatalf("b<-a: %+v", o)
	}
	a.holds(rules("v2"))
	b.holds(rules("v2"))
}

func TestBothEditedKeepsTheLoser(t *testing.T) {
	a, b := newBox(t, uuid1, rules("v1"), 1000), newBox(t, uuid2, nil, 0)
	b.pull(a, false, Applied)
	a.write(rules("from-a"), 3000)
	b.write(rules("from-b, later"), 4000)
	a.pull(b, false, Applied)
	a.holds(rules("from-b, later"))
	b.pull(a, false, InSync)
	list, _ := a.l.Backups.List(uBOID)
	if len(list) != 1 {
		t.Fatalf("%d backups, want the losing edit", len(list))
	}
	if _, err := a.l.Restore(uBOID, list[0]); err != nil {
		t.Fatal(err)
	}
	a.holds(rules("from-a"))
}

// Settings edited after the run started must be seen before they are replaced.
func TestEditDuringTheRunIsNotOverwritten(t *testing.T) {
	a, b := newBox(t, uuid1, rules("v1"), 1000), newBox(t, uuid2, nil, 0)
	b.pull(a, false, Applied)
	old := a.offer()
	b.offer()
	b.write(rules("edited mid-run"), time.Now().Unix())
	if o := b.pullOffer(old, false); o.Action != LocalNewer {
		t.Fatalf("%+v", o)
	}
	b.holds(rules("edited mid-run"))
}

func TestRestoreUndoesASyncAndSpreads(t *testing.T) {
	a, b := newBox(t, uuid1, rules("wanted"), 1000), newBox(t, uuid2, rules("mistake"), 2000)
	a.pull(b, true, Applied)
	a.holds(rules("mistake"))
	list, err := a.l.Backups.List(uBOID)
	if err != nil || len(list) != 1 {
		t.Fatalf("backups: %v, %v", list, err)
	}
	if _, err := a.l.Restore(uBOID, list[0]); err != nil {
		t.Fatal(err)
	}
	a.holds(rules("wanted"))
	a.pull(b, false, LocalNewer)
	b.pull(a, false, Applied)
	b.holds(rules("wanted"))
	if list, _ = a.l.Backups.List(uBOID); len(list) != 2 {
		t.Fatalf("restore kept %d backups, want 2: it must be undoable too", len(list))
	}
}

func TestNoBackupNoApply(t *testing.T) {
	a, b := newBox(t, uuid1, rules("a"), 1000), newBox(t, uuid2, rules("b"), 1000)
	// A file where the backup directory should go.
	cfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "backups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.l.Backups = backup.Open(cfg, b.profile)
	b.pull(a, true, Failed)
	b.holds(rules("b"))
}

func TestLockedProfileIsNotWritten(t *testing.T) {
	a, b := newBox(t, uuid1, rules("a"), 1000), newBox(t, uuid2, nil, 0)
	if err := os.WriteFile(filepath.Join(b.profile, "lock"), []byte("running"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.pull(a, false, Locked)
	b.holds(nil)
}

func TestBlockedWhenNotAllowed(t *testing.T) {
	a, b := newBox(t, uuid1, rules("a"), 1000), newBox(t, uuid2, nil, 0)
	out, err := b.l.Pull(servePipe(t, a.offer()), func(string) bool { return false }, true)
	if err != nil || len(out) != 1 || out[0].Action != Blocked {
		t.Fatalf("%+v, %v", out, err)
	}
}

// A gusset from before v0.2.0 dates its offer when it starts and sends no
// version, so it always looked newest.
func TestOlderPeerCannotOverwrite(t *testing.T) {
	a, b := newBox(t, uuid1, rules("old peer"), 1000), newBox(t, uuid2, rules("mine"), 1000)
	strip := func(o transport.StaticSource) transport.StaticSource {
		var cat map[string]map[string]any
		if err := json.Unmarshal(o.OfferBlob, &cat); err != nil {
			t.Fatal(err)
		}
		delete(cat[uBOID], "lineage")
		o.OfferBlob, _ = json.Marshal(cat)
		return o
	}
	if o := b.pullOffer(strip(a.offer()), false); o.Action != Conflict {
		t.Fatalf("%+v", o)
	}
	b.holds(rules("mine"))
	if o := b.pullOffer(strip(a.offer()), true); o.Action != Applied {
		t.Fatalf("%+v", o)
	}
	b.holds(rules("old peer"))
}

// What an older gusset checks: the manifest's signature must not cover the
// version, or it could no longer read our offers.
func TestManifestVerifiesWithoutTheVersion(t *testing.T) {
	a := newBox(t, uuid1, rules("a"), 1000)
	var cat Catalog
	if err := json.Unmarshal(a.offer().OfferBlob, &cat); err != nil {
		t.Fatal(err)
	}
	if cat[uBOID].Lineage == nil {
		t.Fatal("no version in the offer")
	}
	if err := cat[uBOID].Verify(a.l.Keys); err != nil {
		t.Fatal(err)
	}
}
