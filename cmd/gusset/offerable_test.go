package main

import (
	"slices"
	"testing"
)

func TestOfferable(t *testing.T) {
	installed := map[string]string{"b@x": "2", "a@x": "1", "blocked@x": "3"}
	allow := func(id string) bool { return id != "blocked@x" }

	if got := offerable(installed, allow, false); !slices.Equal(got, []string{"a@x", "b@x"}) {
		t.Fatalf("offerable = %v, want the allowlisted ids, sorted", got)
	}
	// A machine being seeded must not offer the settings it is about to discard:
	// its later timestamp would make the established peer take them.
	if got := offerable(installed, allow, true); len(got) != 0 {
		t.Fatalf("offerable with force = %v, want none", got)
	}
}
