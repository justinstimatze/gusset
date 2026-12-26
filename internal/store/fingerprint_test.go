package store_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/justinstimatze/gusset/internal/store"
	"github.com/justinstimatze/gusset/internal/storetest"
)

const (
	ubo   = "uBlock0@raymondhill.net"
	uuidA = "aaaaaaaa-bbbb-2222-cccc-333344445555"
	uuidB = "bbbbbbbb-bbbb-2222-cccc-333344445555"
)

func fingerprint(t *testing.T, ext, uuid string, settings map[string]string) string {
	t.Helper()
	p := storetest.Profile(t, ext, uuid)
	storetest.Write(t, p, uuid, settings, time.Unix(1000, 0))
	snap, err := store.NewFirefox(p).Snapshot(ext, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Written.Equal(time.Unix(1000, 0)) {
		t.Fatalf("Written = %v", snap.Written)
	}
	fp, err := store.Fingerprint(snap.Dir)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestFingerprint(t *testing.T) {
	big := strings.Repeat("x", 500)
	base := map[string]string{"user-filters": "a", "cache/easylist": "1", "requestStats": "5", "big": big}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for a, b := range base {
			m[a] = b
		}
		m[k] = v
		return m
	}
	want := fingerprint(t, ubo, uuidA, base)
	for name, c := range map[string]struct {
		ext, uuid string
		settings  map[string]string
		same      bool
	}{
		"another machine":                    {ubo, uuidB, base, true},
		"caches refreshed":                   {ubo, uuidA, with("cache/easylist", "2"), true},
		"a new cache entry":                  {ubo, uuidA, with("cache/selfie/staticMain", big), true},
		"counters moved":                     {ubo, uuidA, with("requestStats", "6"), true},
		"a setting changed":                  {ubo, uuidA, with("user-filters", "b"), false},
		"a setting added":                    {ubo, uuidA, with("netWhitelist", ""), false},
		"a large setting changed":            {ubo, uuidA, with("big", big[1:]+"y"), false},
		"another extension's keys all count": {"other@x", uuidA, with("cache/easylist", "2"), false},
	} {
		if got := fingerprint(t, c.ext, c.uuid, c.settings); (got == want) != c.same {
			t.Errorf("%s: same = %v, want %v", name, got == want, c.same)
		}
	}
}

// Firefox holds the database exclusively while it writes. A snapshot waits.
func TestSnapshotWaitsOutABusyDatabase(t *testing.T) {
	p := storetest.Profile(t, ubo, uuidA)
	storetest.Write(t, p, uuidA, map[string]string{"k": "v"}, time.Now())
	db, err := sql.Open("sqlite", "file:"+storetest.DBPath(p, uuidA))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(700*time.Millisecond, func() { _, _ = db.Exec("ROLLBACK") })
	start := time.Now()
	if _, err := store.NewFirefox(p).Snapshot(ubo, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Fatalf("snapshot took %v; the lock was not in the way", d)
	}
}
