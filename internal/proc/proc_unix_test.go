//go:build !windows

package proc

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestOpenRegularRefusesAPipeWithoutWaitingOnIt(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip("cannot make a FIFO here:", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	done := make(chan error, 1)
	go func() {
		file, _, err := OpenRegular(root, "pipe", nil)
		if err == nil {
			_ = file.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO was opened as a file")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO blocked")
	}
}

func TestOpenRegularTakesOnlyTheOwnersFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	me := &User{Name: "me", UID: uint32(os.Getuid())}
	file, _, err := OpenRegular(root, "a.txt", me)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if _, _, err := OpenRegular(root, "a.txt", &User{Name: "other", UID: me.UID + 1}); err == nil {
		t.Fatal("opened a file of another user")
	}
}

func TestReachableNamesTheDirectoryAUserCannotEnter(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the temporary directory's parents")
	}
	base := t.TempDir()
	// NOTE: the test's own directory and the one above it start as 0700
	os.Chmod(filepath.Dir(base), 0o711)
	os.Chmod(base, 0o711)
	other := &User{Name: "other", UID: uint32(os.Getuid()) + 1, GID: 1 << 30}
	if err := Reachable(base, other); err != nil {
		t.Skip("the temporary directory is out of reach already:", err)
	}
	locked := filepath.Join(base, "locked")
	os.Mkdir(locked, 0o700)
	inside := filepath.Join(locked, "workspaces")
	if err := Reachable(inside, other); err == nil {
		t.Fatal("a directory only its owner enters looked reachable")
	}
	os.Chmod(locked, 0o711)
	if err := Reachable(inside, other); err != nil {
		t.Fatal(err)
	}
}
