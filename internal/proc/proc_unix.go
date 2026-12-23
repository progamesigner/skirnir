//go:build !windows

package proc

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Group is a started process and the process group it leads.
type Group struct {
	pid int
	// A variable all it starts inherits, also what leaves the process group.
	mark string
	// The sessions of all that still descended from it when it was told to stop.
	sessions map[int]bool
}

// process is what Linux tells of a running process.
type process struct{ parent, session int }

// Prepare makes the command lead a session of its own, as `as` when given.
func Prepare(cmd *exec.Cmd, as *User) {
	attr := &syscall.SysProcAttr{Setsid: true}
	if as != nil {
		attr.Credential = &syscall.Credential{Uid: as.UID, Gid: as.GID, Groups: as.Groups}
	}
	tie(attr)
	cmd.SysProcAttr = attr
}

// Start starts a prepared command.
func Start(cmd *exec.Cmd) (*Group, error) {
	mark := "SKIRNIR_GROUP=" + rand.Text()
	cmd.Env = append(cmd.Environ(), mark)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &Group{pid: cmd.Process.Pid, mark: mark, sessions: map[int]bool{}}, nil
}

// Stop asks the whole group to stop.
func (g *Group) Stop() { g.signal(syscall.SIGTERM) }

// Kill ends the whole group and what left it, also once its leader has exited; not what
// was detached from it on purpose, such as a tmux server.
func (g *Group) Kill() {
	g.signal(syscall.SIGKILL)
	// NOTE: one pass misses what is being started meanwhile
	for range 10 {
		if !g.killMarked() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// killMarked kills every process that carries the mark and answers whether there was one.
func (g *Group) killMarked() bool {
	found := false
	running := processes()
	for pid, seen := range running {
		// NOTE: a command that ended leaves its session without a leader; a daemon leads its own
		_, led := running[seen.session]
		if led && !g.sessions[seen.session] || !g.marks(pid) {
			continue
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		// NOTE: looked at again now that it is held, so a reused pid is never killed
		if g.marks(pid) && process.Kill() == nil {
			found = true
		}
		_ = process.Release()
	}
	return found
}

// follow notes the sessions of all that descends from the harness, as each command it runs.
func (g *Group) follow() {
	running := processes()
	family := map[int]bool{g.pid: true}
	for size := 0; size < len(family); {
		size = len(family)
		for pid, seen := range running {
			if family[seen.parent] {
				family[pid] = true
			}
		}
	}
	for pid := range family {
		g.sessions[running[pid].session] = true
	}
}

// processes lists what runs now; only Linux shows it, elsewhere this finds none.
func processes() map[int]process {
	running := map[int]process{}
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, stat := range stats {
		data, _ := os.ReadFile(stat)
		// NOTE: a name in brackets, which may hold any character, then state, parent, group, session
		fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(fields) < 4 || fields[0] == "Z" {
			continue
		}
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(stat)))
		parent, _ := strconv.Atoi(fields[1])
		session, _ := strconv.Atoi(fields[3])
		running[pid] = process{parent, session}
	}
	return running
}

func (g *Group) marks(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	return err == nil && slices.Contains(strings.Split(string(data), "\x00"), g.mark)
}

func (g *Group) Close() {}

func (g *Group) signal(signal syscall.Signal) {
	g.follow()
	// NOTE: ESRCH only says the group is already gone
	_ = syscall.Kill(-g.pid, signal)
}

// Lookup finds the user harnesses run as.
func Lookup(name string) (*User, error) {
	found, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	uid, err1 := strconv.ParseUint(found.Uid, 10, 32)
	gid, err2 := strconv.ParseUint(found.Gid, 10, 32)
	if err := errors.Join(err1, err2); err != nil {
		return nil, fmt.Errorf("user %s: %w", name, err)
	}
	ids, err := found.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("user %s: %w", name, err)
	}
	groups := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if n, err := strconv.ParseUint(id, 10, 32); err == nil {
			groups = append(groups, uint32(n))
		}
	}
	return &User{
		Name: found.Username, Home: found.HomeDir,
		UID: uint32(uid), GID: uint32(gid), Groups: groups,
	}, nil
}

// NOTE: O_NONBLOCK keeps a FIFO left in place of a file from blocking the open
const openFlags = syscall.O_NONBLOCK

func ownedBy(info fs.FileInfo, u *User) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == u.UID
}

func enters(info fs.FileInfo, u *User) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	mode := info.Mode().Perm()
	switch {
	case stat.Uid == u.UID:
		return mode&0o100 != 0
	case stat.Gid == u.GID || slices.Contains(u.Groups, stat.Gid):
		return mode&0o010 != 0
	}
	return mode&0o001 != 0
}
