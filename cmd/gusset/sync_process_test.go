package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/justinstimatze/gusset/internal/storetest"
)

func buildGusset(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "gusset")
	if runtime.GOOS == "windows" {
		bin += ".exe" // Windows runs nothing without it
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// proc runs the built binary as one machine: its own config and profile.
type proc struct {
	t                    *testing.T
	bin, profile, config string
	uuid                 string
}

func (p proc) cmd(args ...string) *exec.Cmd {
	c := exec.Command(p.bin, args...)
	c.Env = append(os.Environ(), "GUSSET_CONFIG_DIR="+p.config, "GUSSET_PROFILE="+p.profile,
		"GUSSET_PASSPHRASE_FILE=", "GUSSET_PASSPHRASE="+twoBoxPass)
	return c
}

func (p proc) run(wantOK bool, args ...string) string {
	p.t.Helper()
	out, err := p.cmd(args...).CombinedOutput()
	if (err == nil) != wantOK {
		p.t.Fatalf("gusset %v: err = %v, want ok = %v\n%s", args, err, wantOK, out)
	}
	return string(out)
}

func (p proc) filters() string {
	p.t.Helper()
	return storetest.Read(p.t, p.profile, p.uuid)["user-filters"]
}

// serve runs a sync in the background and returns its address and a function
// that waits for it to end.
func (p proc) serve(window string) (string, func() (string, error)) {
	p.t.Helper()
	addr := freeLoopbackAddr(p.t)
	c := p.cmd("sync", "--extensions", twoBoxExt, "--listen", addr, "--for", window)
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() {
		_ = c.Process.Kill()
		_ = c.Wait() // Windows can't delete a binary that is still running
	})
	waitForListener(p.t, addr, 30*time.Second)
	return addr, func() (string, error) { err := c.Wait(); return out.String(), err }
}

// TestSyncProcesses walks the README's life of two machines with real processes
// and synthetic profiles, so it runs where there is no Firefox: a first sync that
// refuses to guess, a seed, an edit, and undoing an overwrite.
func TestSyncProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process test in -short mode")
	}
	bin := buildGusset(t)
	machine := func(uuid, filters string, at int64) proc {
		p := proc{t, bin, storetest.Profile(t, twoBoxExt, uuid), t.TempDir(), uuid}
		storetest.Write(t, p.profile, uuid, map[string]string{"user-filters": filters}, time.Unix(at, 0))
		return p
	}
	a := machine("11111111-bbbb-2222-cccc-333344445555", "mine", 1000)
	b := machine("22222222-bbbb-2222-cccc-333344445555", "defaults", 2000)
	sync := []string{"sync", "--extensions", twoBoxExt, "--once", "--peer"}

	addr, _ := a.serve("60s")
	out := b.run(false, append(sync, addr)...)
	if !strings.Contains(out, "never synced") || b.filters() != "defaults" {
		t.Fatalf("first sync should refuse to guess; b = %q\n%s", b.filters(), out)
	}
	out = b.run(true, append(sync, addr, "--force")...)
	if b.filters() != "mine" || !strings.Contains(out, "gusset restore") {
		t.Fatalf("seed: b = %q\n%s", b.filters(), out)
	}
	if a.filters() != "mine" {
		t.Fatalf("the seed changed its source: %q", a.filters())
	}

	storetest.Write(t, b.profile, b.uuid, map[string]string{"user-filters": "edited on b"}, time.Unix(3000, 0))
	addrB, _ := b.serve("60s")
	a.run(true, append(sync, addrB)...)
	if a.filters() != "edited on b" {
		t.Fatalf("b's edit did not reach a: %q", a.filters())
	}

	list := a.run(true, "restore")
	name := regexp.MustCompile(`\d{8}-\d{6}\.\d{3}`).FindString(list)
	if name == "" {
		t.Fatalf("no backup listed:\n%s", list)
	}
	a.run(true, "restore", twoBoxExt, name)
	if a.filters() != "mine" {
		t.Fatalf("restore: %q", a.filters())
	}
	a.run(false, "restore", twoBoxExt, "20000101-000000.000")
	a.run(true, "allow", twoBoxExt)
	if st := a.run(true, "status"); !strings.Contains(st, "last synced:   20") || !strings.Contains(st, "backups:       2") {
		t.Fatalf("status:\n%s", st)
	}
}

func TestSyncFailuresExitNonZero(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process test in -short mode")
	}
	bin := buildGusset(t)
	p := proc{t, bin, storetest.Profile(t, twoBoxExt, twoBoxTarget), t.TempDir(), twoBoxTarget}
	storetest.Write(t, p.profile, p.uuid, map[string]string{"user-filters": "x"}, time.Unix(1000, 0))

	if out := p.run(false, "sync", "--extensions", twoBoxExt, "--peer", freeLoopbackAddr(t), "--for", "2s"); !strings.Contains(out, "couldn't reach") {
		t.Errorf("nobody there:\n%s", out)
	}
	addr, wait := p.serve("4s")
	other := p.cmd("sync", "--extensions", twoBoxExt, "--peer", addr, "--for", "2s")
	other.Env = append(other.Env, "GUSSET_PASSPHRASE=another eight word passphrase for this one test")
	out, err := other.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "is the passphrase the same") {
		t.Errorf("wrong passphrase: err = %v\n%s", err, out)
	}
	if out, err := wait(); err == nil {
		t.Errorf("a run that met only a rejected peer exited 0:\n%s", out)
	}
}
