// Package testutil provides shared test setup and assertions.
package testutil

import "testing"

// Check stops a test when a required setup step fails.
func Check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Cleanup reports a deferred cleanup error without stopping other cleanup.
func Cleanup(t testing.TB, release func() error) {
	t.Helper()
	if err := release(); err != nil {
		t.Errorf("cleanup: %v", err)
	}
}
