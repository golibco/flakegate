package copies

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestFixedPort listens on a fixed port for a moment. Run one at a time it
// passes; two copies at once cannot both have the port.
func TestFixedPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:47613")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	l.Close()
}

// TestFixedFile round-trips data through a fixed path. Two copies at once
// overwrite each other's file.
func TestFixedFile(t *testing.T) {
	path := filepath.Join(os.TempDir(), "flakegate-fixture-copies.txt")
	if err := RoundTrip(path, strconv.Itoa(os.Getpid())); err != nil {
		t.Fatal(err)
	}
}

// TestOwnDir round-trips data through its own directory, so copies do not collide.
func TestOwnDir(t *testing.T) {
	if err := RoundTrip(filepath.Join(t.TempDir(), "data.txt"), strconv.Itoa(os.Getpid())); err != nil {
		t.Fatal(err)
	}
}
