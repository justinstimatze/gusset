package status

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func TestModel_SnapshotSorted(t *testing.T) {
	m := New()
	m.SetPeer(Peer{DeviceID: "zeta", State: Connected, Link: LinkLAN})
	m.SetPeer(Peer{DeviceID: "alpha", State: Unreachable, Reason: PeerOffline})
	m.SetExtSync(ExtSync{Extension: "b@x", DeviceID: "zeta", State: InSync})
	m.SetExtSync(ExtSync{Extension: "a@x", DeviceID: "zeta", State: Pushing, Remaining: 3})

	snap := m.Snapshot()
	if len(snap.Peers) != 2 || snap.Peers[0].DeviceID != "alpha" {
		t.Fatalf("peers not sorted by device id: %+v", snap.Peers)
	}
	if len(snap.Extensions) != 2 || snap.Extensions[0].Extension != "a@x" {
		t.Fatalf("extensions not sorted: %+v", snap.Extensions)
	}
}

func TestModel_RemovePeerDropsItsExtensions(t *testing.T) {
	m := New()
	m.SetPeer(Peer{DeviceID: "laptop", State: Connected, Link: LinkLAN})
	m.SetExtSync(ExtSync{Extension: "uBlock0@x", DeviceID: "laptop", State: InSync})
	m.SetExtSync(ExtSync{Extension: "uBlock0@x", DeviceID: "phone", State: Stale})

	m.RemovePeer("laptop")
	snap := m.Snapshot()
	if len(snap.Peers) != 0 {
		t.Errorf("peer not removed: %+v", snap.Peers)
	}
	if len(snap.Extensions) != 1 || snap.Extensions[0].DeviceID != "phone" {
		t.Errorf("removing a peer should drop only its extension entries: %+v", snap.Extensions)
	}
}

func TestModel_SnapshotIsACopy(t *testing.T) {
	m := New()
	m.SetPeer(Peer{DeviceID: "a", State: Connected})
	snap := m.Snapshot()
	snap.Peers[0].State = Unreachable // mutate the copy
	if got := m.Snapshot().Peers[0].State; got != Connected {
		t.Fatalf("snapshot aliased internal state: %v", got)
	}
}

func TestModel_ConcurrentAccess(t *testing.T) {
	m := New()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := string(rune('a' + i%5))
			m.SetPeer(Peer{DeviceID: id, State: Connected})
			m.SetExtSync(ExtSync{Extension: "e", DeviceID: id, State: InSync})
			_ = m.Snapshot()
		}(i)
	}
	wg.Wait()
}

// TestNeverSilent is the core invariant: every non-converged state renders a
// non-empty reason, and a non-converged state that arrived without one renders
// the loud fallback rather than a blank.
func TestNeverSilent(t *testing.T) {
	nonConvergedPeers := []Peer{
		{State: Unreachable, Reason: PeerOffline},
		{State: Unreachable}, // missing reason -> loud fallback
	}
	for _, p := range nonConvergedPeers {
		if PeerWhy(p) == "" {
			t.Errorf("unreachable peer rendered no reason: %+v", p)
		}
	}
	if !strings.Contains(PeerWhy(Peer{State: Unreachable}), "report") {
		t.Error("missing-reason peer should render the loud fallback")
	}
	if PeerWhy(Peer{State: Connected}) != "" {
		t.Error("connected peer should need no reason")
	}

	nonConvergedExts := []ExtSync{
		{State: Pushing, Remaining: 5},
		{State: Pulling, Remaining: 2},
		{State: Stale},
		{State: Blocked},
		{State: Pending},
		{State: Errored}, // missing detail -> loud fallback
	}
	for _, e := range nonConvergedExts {
		if ExtWhy(e) == "" {
			t.Errorf("non-converged ext rendered no reason: %+v", e)
		}
	}
	if !strings.Contains(ExtWhy(ExtSync{State: Errored}), "report") {
		t.Error("errored ext without detail should render the loud fallback")
	}
	if ExtWhy(ExtSync{State: InSync}) != "" {
		t.Error("in-sync ext should need no reason")
	}
}

func TestRender_EmptyIsExplicit(t *testing.T) {
	var buf bytes.Buffer
	Render(&buf, New().Snapshot(), 1_750_000_000)
	out := buf.String()
	if !strings.Contains(out, "none paired yet") || !strings.Contains(out, "none compared with a peer yet") {
		t.Fatalf("empty status should explain itself, got:\n%s", out)
	}
}

func TestRender_ShowsReasons(t *testing.T) {
	m := New()
	m.SetPeer(Peer{DeviceID: "phone", Name: "Phone", State: Unreachable, Reason: AuthFailed, Since: 1_749_999_400})
	m.SetExtSync(ExtSync{Extension: "uBlock0@x", DeviceID: "phone", State: Blocked, Detail: "denylisted (override with --force)", Since: 1_749_999_000})

	var buf bytes.Buffer
	Render(&buf, m.Snapshot(), 1_750_000_000)
	out := buf.String()
	for _, want := range []string{"Phone", "auth-failed", "10m ago", "uBlock0@x", "denylisted"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q in:\n%s", want, out)
		}
	}
}

func TestRender_SanitizesPeerSuppliedStrings(t *testing.T) {
	// A peer controls its beacon label and an error detail; both reach the
	// terminal. An embedded ANSI escape / control sequence must not survive the
	// render — it is neutralized, not executed.
	m := New()
	m.SetPeer(Peer{
		DeviceID: "evil\x1b[2Jname\r",
		State:    Unreachable, Reason: PeerOffline,
		Detail: "dial \x07\x1b[31mfailed", Since: 1_749_999_000,
	})
	m.SetExtSync(ExtSync{Extension: "ext\x1b]0;pwned\x07", DeviceID: "evil\x1bID", State: Errored, Detail: "boom\x1b[0m", Since: 1_749_999_000})

	var buf bytes.Buffer
	Render(&buf, m.Snapshot(), 1_750_000_000)
	out := buf.String()

	for _, bad := range []string{"\x1b", "\x07", "\r"} {
		if strings.ContainsRune(out, []rune(bad)[0]) {
			t.Fatalf("render leaked control byte %q into terminal output:\n%q", bad, out)
		}
	}
	// The benign parts of the names still render (just with the control bytes
	// replaced), so the user can still tell which peer it is.
	if !strings.Contains(out, "evil") || !strings.Contains(out, "name") {
		t.Errorf("sanitize stripped too much; printable text should survive:\n%s", out)
	}
}

func TestModel_EchoStreamsLogLinesLive(t *testing.T) {
	// SetEcho makes each Log line stream as it is appended, so a bare CLI run
	// shows progress instead of only the end-of-run grid. The echoed line carries
	// the level glyph and the message, and — because a message can embed a
	// peer-supplied label — is sanitized exactly as Render is.
	var buf bytes.Buffer
	m := New()
	m.SetEcho(&buf)
	m.Log(1_750_000_000, LogOK, "applied uBlock0 from evil\x1b[2Jpeer")

	out := buf.String()
	if !strings.HasPrefix(out, "✓ ") {
		t.Errorf("expected the LogOK glyph prefix, got %q", out)
	}
	if !strings.Contains(out, "applied uBlock0 from evil") {
		t.Errorf("expected the message to survive, got %q", out)
	}
	if strings.ContainsRune(out, '\x1b') {
		t.Errorf("echo leaked a control byte into the terminal: %q", out)
	}

	// A nil echo (the default) must not panic and must write nothing extra.
	m.SetEcho(nil)
	buf.Reset()
	m.Log(1_750_000_001, LogInfo, "dialing 192.168.4.26:9001")
	if buf.Len() != 0 {
		t.Errorf("disabled echo still wrote %q", buf.String())
	}
}

func TestSnapshot_JSONShape(t *testing.T) {
	m := New()
	m.SetPeer(Peer{DeviceID: "a", State: Connected, Link: LinkLAN, Since: 1})
	b, err := json.Marshal(m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	// The WS and extension consume this shape; check the stable field names.
	for _, want := range []string{`"peers"`, `"device_id":"a"`, `"state":"connected"`, `"link":"lan"`, `"extensions"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("json missing %q in %s", want, b)
		}
	}
}
