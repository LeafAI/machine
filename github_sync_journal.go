package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A private, append-only per-repository journal and flock prevent concurrent
// creation on the same Runner home, including across server restarts. A pending
// creation with no matching remote marker is never automatically replayed.
type syncJournal struct {
	file    *os.File
	states  map[string]string
	dry     bool
	release func()
}

const syncJournalLimit = 2 << 20

func syncJournalError(msg string) error { return githubFailure("journal_unavailable", msg) }
func syncPrivateInfo(st os.FileInfo, dir bool) bool {
	if st == nil || st.Mode().Perm()&0077 != 0 {
		return false
	}
	if dir && !st.IsDir() || !dir && !st.Mode().IsRegular() {
		return false
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Geteuid())
}

// Serialize journal initialization and use within this process before
// opening the filesystem lock. The flock still protects separate processes.
// Different journal keys remain independent and waiters honor cancellation.
type syncJournalGate struct {
	token chan struct{}
	refs  int
}

var syncJournalGates = struct {
	sync.Mutex
	gates map[string]*syncJournalGate
}{gates: map[string]*syncJournalGate{}}

func acquireSyncJournalGate(ctx context.Context, key string) (func(), error) {
	syncJournalGates.Lock()
	g := syncJournalGates.gates[key]
	if g == nil {
		g = &syncJournalGate{token: make(chan struct{}, 1)}
		syncJournalGates.gates[key] = g
	}
	g.refs++
	syncJournalGates.Unlock()
	drop := func() {
		syncJournalGates.Lock()
		defer syncJournalGates.Unlock()
		g.refs--
		if g.refs == 0 {
			delete(syncJournalGates.gates, key)
		}
	}
	select {
	case g.token <- struct{}{}:
		if ctx.Err() != nil {
			<-g.token
			drop()
			return nil, githubFailure("cancelled", "cancelled waiting for synchronization journal")
		}
		return func() { <-g.token; drop() }, nil
	case <-ctx.Done():
		drop()
		return nil, githubFailure("cancelled", "cancelled waiting for synchronization journal")
	}
}

func openSyncJournal(ctx context.Context, repo string, dry bool) (*syncJournal, error) {
	j := &syncJournal{states: map[string]string{}, dry: dry}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, syncJournalError("cannot locate synchronization journal")
	}
	dir := filepath.Join(home, ".config", "machine-github-sync")
	hash := sha256.Sum256([]byte(strings.ToLower(repo)))
	name := hex.EncodeToString(hash[:]) + ".jsonl"
	release, err := acquireSyncJournalGate(ctx, filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	j.release = release
	success := false
	defer func() {
		if !success {
			release()
		}
	}()
	if !dry {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return nil, syncJournalError("cannot create synchronization journal directory")
		}
	}
	st, err := os.Lstat(dir)
	if dry && errors.Is(err, os.ErrNotExist) {
		success = true
		return j, nil
	}
	if err != nil || !syncPrivateInfo(st, true) {
		return nil, syncJournalError("synchronization journal directory must be private and owned by server user")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, syncJournalError("cannot open synchronization journal directory")
	}
	defer root.Close()
	actual, err := root.Stat(".")
	if err != nil || !syncPrivateInfo(actual, true) {
		return nil, syncJournalError("synchronization journal directory identity changed")
	}
	flags := os.O_RDONLY
	if !dry {
		flags = os.O_RDWR | os.O_CREATE | os.O_APPEND
	}
	f, err := root.OpenFile(name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if dry && errors.Is(err, os.ErrNotExist) {
		success = true
		return j, nil
	}
	if err != nil {
		return nil, syncJournalError("cannot open synchronization journal")
	}
	j.file = f
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	st, err = f.Stat()
	if err != nil || !syncPrivateInfo(st, false) {
		return nil, syncJournalError("synchronization journal must be a private regular file")
	}
	if owner, ok := st.Sys().(*syscall.Stat_t); !ok || owner.Nlink != 1 {
		return nil, syncJournalError("synchronization journal must not be hard linked")
	}
	lock := syscall.LOCK_EX
	if dry {
		lock = syscall.LOCK_SH
	}
	for {
		err = syscall.Flock(int(f.Fd()), lock|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return nil, syncJournalError("cannot lock synchronization journal")
		}
		if !githubWait(ctx, 50*time.Millisecond) {
			return nil, githubFailure("cancelled", "cancelled waiting for synchronization journal")
		}
	}
	if !dry {
		// Persist the directory entry before any pending creation is recorded.
		d, e := root.Open(".")
		if e != nil {
			return nil, syncJournalError("cannot open journal directory for sync")
		}
		e = d.Sync()
		d.Close()
		if e != nil {
			return nil, syncJournalError("cannot sync journal directory")
		}
		// Persist the journal directory entry in its parent as well. In normal
		// installations .config already exists and contains machine.yaml.
		for _, parent := range []string{filepath.Dir(dir), home} {
			d, e := os.Open(parent)
			if e != nil {
				return nil, syncJournalError("cannot open journal parent directory")
			}
			e = d.Sync()
			d.Close()
			if e != nil {
				return nil, syncJournalError("cannot sync journal parent directory")
			}
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, syncJournalLimit+1))
	if err != nil || len(data) > syncJournalLimit {
		return nil, syncJournalError("synchronization journal unreadable or too large")
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return nil, syncJournalError("incomplete journal record; reconcile manually before continuing")
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		var rec struct {
			ID    string `json:"id"`
			State string `json:"state"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || !syncValidExternalID(rec.ID) {
			return nil, syncJournalError("invalid synchronization journal record")
		}
		if rec.State != "pending" && rec.State != "clear" {
			n, e := strconv.Atoi(rec.State)
			if e != nil || n < 1 {
				return nil, syncJournalError("invalid synchronization journal state")
			}
		}
		j.states[rec.ID] = rec.State
	}
	ok = true
	success = true
	return j, nil
}
func (j *syncJournal) close() {
	if j.file != nil {
		j.file.Close()
		j.file = nil
	}
	if j.release != nil {
		j.release()
		j.release = nil
	}
}
func (j *syncJournal) set(id, state string) error {
	if j.dry || j.file == nil {
		return syncJournalError("journal is read-only")
	}
	if j.states[id] == state {
		return nil
	}
	b, err := json.Marshal(struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}{id, state})
	if err != nil {
		return syncJournalError("cannot encode synchronization record")
	}
	b = append(b, '\n')
	st, err := j.file.Stat()
	if err != nil || st.Size()+int64(len(b)) > syncJournalLimit {
		return syncJournalError("synchronization journal is full")
	}
	if n, e := j.file.Write(b); e != nil || n != len(b) {
		return syncJournalError("cannot persist synchronization record")
	}
	if err = j.file.Sync(); err != nil {
		return syncJournalError("cannot sync synchronization record")
	}
	j.states[id] = state
	return nil
}
