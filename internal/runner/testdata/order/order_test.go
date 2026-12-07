// Package order holds test fixtures for the order check: TestVictim passes on
// its own, and fails whenever TestPolluter has run before it in the same process.
package order

import "testing"

var cache = map[string]string{}

// TestPolluter leaves an entry in the shared cache and does not remove it.
func TestPolluter(t *testing.T) { cache["user"] = "admin" }

// TestVictim assumes the cache starts empty.
func TestVictim(t *testing.T) {
	if len(cache) != 0 {
		t.Fatalf("cache not empty: %v", cache)
	}
}

func TestA(t *testing.T) {}
func TestB(t *testing.T) {}
func TestC(t *testing.T) {}
func TestD(t *testing.T) {}
func TestE(t *testing.T) {}
