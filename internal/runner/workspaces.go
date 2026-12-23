package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/progamesigner/skirnir/internal/proc"
)

// notes is the directory beside the workspaces with an empty file for each one Skírnir made.
const notes = ".skirnir"

var unsafeKey = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Workspaces gives each workspace key a directory; the runs that share a key take turns in it.
type Workspaces struct {
	root  string
	idle  time.Duration
	owner *proc.User

	mu   sync.Mutex
	keys map[string]*slot
}

type slot struct {
	// Runs holding or waiting for the key; its directory stays while any does.
	users int
	turn  chan struct{}
}

func NewWorkspaces(root string, idle time.Duration, owner *proc.User) *Workspaces {
	return &Workspaces{root: root, idle: idle, owner: owner, keys: map[string]*slot{}}
}

// Path is the key's directory: a readable slug, and a digest that keeps keys apart.
func (w *Workspaces) Path(key string) string {
	slug := strings.Trim(unsafeKey.ReplaceAllString(key, "-"), "-.")
	if len(slug) > 48 {
		slug = slug[:48]
	}
	sum := sha256.Sum256([]byte(key))
	digest := hex.EncodeToString(sum[:])[:12]
	if slug == "" {
		return filepath.Join(w.root, digest)
	}
	return filepath.Join(w.root, slug+"-"+digest)
}

// Hold waits for the key's turn and answers its directory; release lets the next run in.
func (w *Workspaces) Hold(ctx context.Context, key string) (path string, release func(), err error) {
	w.mu.Lock()
	s := w.keys[key]
	if s == nil {
		s = &slot{turn: make(chan struct{}, 1)}
		w.keys[key] = s
	}
	s.users++
	w.mu.Unlock()
	leave := func() {
		w.mu.Lock()
		if s.users--; s.users == 0 {
			delete(w.keys, key)
		}
		w.mu.Unlock()
	}
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		leave()
		return "", nil, ctx.Err()
	}
	path = w.Path(key)
	if err := w.make(path); err != nil {
		<-s.turn
		leave()
		return "", nil, err
	}
	return path, func() {
		// NOTE: the idle clock starts when the last run lets go
		now := time.Now()
		_ = os.Chtimes(path, now, now)
		<-s.turn
		leave()
	}, nil
}

func (w *Workspaces) make(path string) error {
	// NOTE: another owner may enter its own directory here, but not list the others
	mode := os.FileMode(0o700)
	if w.owner != nil {
		mode = 0o711
	}
	var made []string
	for dir := w.root; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); err == nil || filepath.Dir(dir) == dir {
			break
		}
		made = append(made, dir)
	}
	if err := os.MkdirAll(w.root, mode); err != nil {
		return err
	}
	// NOTE: root's umask may take away what the owner needs to pass through
	for _, dir := range made {
		if err := os.Chmod(dir, mode); err != nil {
			return err
		}
	}
	if err := os.Mkdir(filepath.Join(w.root, notes), 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	// NOTE: noted first, so there is never a workspace the sweep does not know
	if err := os.WriteFile(w.note(filepath.Base(path)), nil, 0o600); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	if w.owner != nil {
		// NOTE: the harness runs as the owner and must be able to write its workspace
		return os.Lchown(path, int(w.owner.UID), int(w.owner.GID))
	}
	return nil
}

// Remove deletes the key's directory unless a run holds or waits for it.
func (w *Workspaces) Remove(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.keys[key] == nil {
		w.delete(filepath.Base(w.Path(key)))
	}
}

// note is where Skírnir notes that it made the directory of that name.
func (w *Workspaces) note(name string) string { return filepath.Join(w.root, notes, name) }

func (w *Workspaces) delete(name string) {
	if os.RemoveAll(filepath.Join(w.root, name)) == nil {
		_ = os.Remove(w.note(name))
	}
}

// Sweep deletes the workspaces no run has held for the idle time, and nothing else there.
func (w *Workspaces) Sweep() {
	w.mu.Lock()
	defer w.mu.Unlock()
	held := map[string]bool{}
	for key := range w.keys {
		held[filepath.Base(w.Path(key))] = true
	}
	noted, err := os.ReadDir(filepath.Join(w.root, notes))
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-w.idle)
	for _, entry := range noted {
		if held[entry.Name()] {
			continue
		}
		info, err := os.Lstat(filepath.Join(w.root, entry.Name()))
		gone := errors.Is(err, fs.ErrNotExist)
		if gone || err == nil && info.IsDir() && info.ModTime().Before(cutoff) {
			w.delete(entry.Name())
		}
	}
}
