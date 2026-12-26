package lineage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const ext = "x@y"

// machine is one device: a ledger plus the settings its store holds.
type machine struct {
	t     *testing.T
	l     *Ledger
	fp    string
	wrote int64
}

func newMachine(t *testing.T, fp string, wrote int64) *machine {
	l := Open(t.TempDir(), "/profile")
	l.now = func() time.Time { return time.Unix(1_000_000, 0) }
	return &machine{t, l, fp, wrote}
}

func (m *machine) edit(fp string, at int64) { m.fp, m.wrote = fp, at }

func (m *machine) version() *Version {
	m.t.Helper()
	v, err := m.l.Observe(ext, m.fp, time.Unix(m.wrote, 0))
	if err != nil {
		m.t.Fatal(err)
	}
	return v
}

// pull is one sync of m from p, as converge.Pull does it.
func (m *machine) pull(p *machine, force bool) (Relation, bool) {
	m.t.Helper()
	ours, theirs := m.version(), p.version()
	rel, diverged := Compare(ours, theirs)
	var err error
	switch {
	case rel == Same:
		err = m.l.Agree(ext, *theirs)
	case rel == Theirs || force:
		m.fp, m.wrote = p.fp, 999_999 // applying writes the store now
		err = m.l.Adopt(ext, *theirs, ours)
	}
	if err != nil {
		m.t.Fatal(err)
	}
	return rel, diverged
}

func want(t *testing.T, m *machine, fp string) {
	t.Helper()
	if m.fp != fp {
		t.Fatalf("settings = %q, want %q", m.fp, fp)
	}
}

func TestNeverSyncedIsLeftAlone(t *testing.T) {
	good, fresh := newMachine(t, "good", 100), newMachine(t, "defaults", 200)
	for range 2 { // a second try must not turn the answer into "newer"
		if rel, _ := good.pull(fresh, false); rel != Unrelated {
			t.Fatalf("good<-fresh = %v, want Unrelated", rel)
		}
		if rel, _ := fresh.pull(good, false); rel != Unrelated {
			t.Fatalf("fresh<-good = %v, want Unrelated", rel)
		}
	}
	want(t, good, "good")
	want(t, fresh, "defaults")
}

// The seed is one-way: the source never hears that it was copied. Its next edit
// must still reach the copy, and the copy's edits must reach it.
func TestAfterSeedEditsFlowBothWays(t *testing.T) {
	a, b := newMachine(t, "v1", 100), newMachine(t, "defaults", 200)
	b.pull(a, true)
	want(t, b, "v1")

	a.edit("v2", 50) // a clock that runs far behind must not matter
	a.pull(b, false)
	b.pull(a, false)
	want(t, a, "v2")
	want(t, b, "v2")

	b.edit("v3", 10)
	b.pull(a, false)
	a.pull(b, false)
	want(t, a, "v3")
	want(t, b, "v3")
}

// Going back to earlier settings is an edit like any other.
func TestRevertWins(t *testing.T) {
	a, b := newMachine(t, "v1", 100), newMachine(t, "", 0)
	b.pull(a, true)
	a.edit("v2", 300)
	b.pull(a, false)
	a.edit("v1", 400)
	a.pull(b, false)
	b.pull(a, false)
	want(t, a, "v1")
	want(t, b, "v1")
}

func TestBothChangedLaterWinsOnBothSides(t *testing.T) {
	a, b := newMachine(t, "v1", 100), newMachine(t, "", 0)
	b.pull(a, true)
	a.edit("from-a", 500)
	b.edit("from-b", 400)
	a.version()
	b.version()
	if rel, diverged := a.pull(b, false); rel != Ours || !diverged {
		t.Fatalf("a<-b = %v, %v", rel, diverged)
	}
	if rel, diverged := b.pull(a, false); rel != Theirs || !diverged {
		t.Fatalf("b<-a = %v, %v", rel, diverged)
	}
	want(t, a, "from-a")
	want(t, b, "from-a")
}

func TestBothChangedSameSecondAgrees(t *testing.T) {
	x := &Version{ID: "aa", Changed: 5, Fingerprint: "1", History: []string{"r"}}
	y := &Version{ID: "bb", Changed: 5, Fingerprint: "2", History: []string{"r"}}
	r1, _ := Compare(x, y)
	r2, _ := Compare(y, x)
	if r1 != Theirs || r2 != Ours {
		t.Fatalf("tie: %v and %v", r1, r2)
	}
}

// Two machines that hold the same settings under different ids are in step, and
// stay so when one of them is edited.
func TestSameSettingsMadeSeparately(t *testing.T) {
	a, b := newMachine(t, "same", 100), newMachine(t, "same", 900)
	a.pull(b, false)
	b.pull(a, false)
	a.edit("next", 10)
	b.pull(a, false)
	want(t, b, "next")
}

// A third machine that missed the exchange takes the winner, not the loser.
func TestThirdMachineCatchesUp(t *testing.T) {
	a, b, c := newMachine(t, "v1", 100), newMachine(t, "", 0), newMachine(t, "", 0)
	b.pull(a, true)
	c.pull(a, true)
	a.edit("from-a", 500)
	b.edit("from-b", 400)
	c.pull(b, false)
	want(t, c, "from-b")
	b.pull(a, false)
	c.pull(b, false)
	want(t, c, "from-a")
}

func TestHistoryIsBounded(t *testing.T) {
	m := newMachine(t, "0", 1)
	for i := range maxHistory + 50 {
		m.edit(fmt.Sprint(i+1), int64(i))
		m.version()
	}
	if n := len(m.version().History); n != maxHistory {
		t.Fatalf("history = %d, want %d", n, maxHistory)
	}
}

func TestDamagedFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lineage.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "/p").Observe(ext, "x", time.Unix(1, 0)); err == nil {
		t.Fatal("a damaged ledger must not read as empty")
	}
}

func TestProfilesAreSeparate(t *testing.T) {
	dir := t.TempDir()
	a, b := Open(dir, "/a"), Open(dir, "/b")
	va, _ := a.Observe(ext, "x", time.Unix(1, 0))
	vb, _ := b.Observe(ext, "x", time.Unix(1, 0))
	if va.ID == vb.ID {
		t.Fatal("two profiles share a record")
	}
}
