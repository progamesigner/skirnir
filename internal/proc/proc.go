// Package proc starts a harness so that it and whatever it starts stop together.
package proc

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// User is who a harness runs as, when the runner runs as someone else.
type User struct {
	Name   string
	Home   string
	UID    uint32
	GID    uint32
	Groups []uint32
}

// OpenRegular opens a regular file under root, or at name without one, never blocking on a pipe.
// With an owner, it must be the owner's file, so root never reads one the owner could not.
func OpenRegular(root *os.Root, name string, owner *User) (*os.File, fs.FileInfo, error) {
	var file *os.File
	var err error
	if root != nil {
		file, err = root.OpenFile(name, os.O_RDONLY|openFlags, 0)
	} else {
		file, err = os.OpenFile(name, os.O_RDONLY|openFlags, 0)
	}
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	switch {
	case err != nil:
	case !info.Mode().IsRegular():
		err = fmt.Errorf("%s is not a regular file", name)
	case owner != nil && !ownedBy(info, owner):
		err = fmt.Errorf("%s is not owned by %s", name, owner.Name)
	}
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// Reachable says why the user cannot enter path, when it cannot.
func Reachable(path string, u *User) error {
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil && !enters(info, u) {
			return fmt.Errorf("%s cannot enter %s", u.Name, dir)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return nil
		}
	}
}
