// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The store keeps, under <work_dir>/notify, what every pentym process on
// the machine shares: the tracker's state, behind a file lock, and the
// outbox, one file per message. A process claims a message by renaming
// it, so two never deliver the same one.
type store struct {
	dir string
}

const (
	stateFile  = "state.json"
	lockName   = "lock"
	outboxDir  = "outbox"
	pendingExt = ".json"
	claimMark  = ".claimed-"
	// staleClaim is when a claim left by a process that died is given up.
	staleClaim = 10 * time.Minute
)

func (s store) outbox() string { return filepath.Join(s.dir, outboxDir) }

// locked runs fn holding the store's lock, which every process on the
// machine takes for the state and for claiming messages. (Renaming alone
// cannot claim a message: on Windows two concurrent renames of one file
// can both succeed.)
func (s store) locked(fn func() error) error {
	if err := os.MkdirAll(s.outbox(), 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(s.dir, lockName), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- our own work directory
	if err != nil {
		return err
	}
	defer func() { _ = lf.Close() }()
	if err := lockFile(lf); err != nil {
		return fmt.Errorf("lock the notification state: %w", err)
	}
	defer func() { _ = unlockFile(lf) }()
	return fn()
}

// update runs fn on the tracker's state under the lock and saves it.
func (s store) update(fn func(*tracker)) error {
	return s.locked(func() error { return s.updateLocked(fn) })
}

func (s store) updateLocked(fn func(*tracker)) error {
	t := &tracker{}
	b, err := os.ReadFile(filepath.Join(s.dir, stateFile)) // #nosec G304 -- our own work directory
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if json.Unmarshal(b, t) != nil {
			t = &tracker{} // unreadable: start afresh rather than stop alerting
		}
	}
	fn(t)
	b, err = json.Marshal(t)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, stateFile), b)
}

// writeAtomic writes a file through a temporary one, so readers never see
// it half-written.
func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp-" + randomHex(4)
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// message is one delivery in the outbox.
type message struct {
	ID        string    `json:"id"`
	Channel   string    `json:"channel"`
	Alert     Alert     `json:"alert"`
	Created   time.Time `json:"created"`
	Next      time.Time `json:"next"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
}

// put adds a message to the outbox.
func (s store) put(m message) error {
	if err := os.MkdirAll(s.outbox(), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.outbox(), m.ID+pendingExt), b)
}

// claimNext takes the outbox's oldest message due by now, renaming it so
// no other process takes it, and stamping the claim with the time, so
// others can tell a live claim from one a dead process left. It returns
// false when none is due. Claims older than staleClaim, by the real
// clock (file times are real), are returned to the outbox first.
func (s store) claimNext(now time.Time) (c claimed, ok bool, err error) {
	err = s.locked(func() error {
		var err error
		c, ok, err = s.claimLocked(now)
		return err
	})
	return c, ok, err
}

func (s store) claimLocked(now time.Time) (claimed, bool, error) {
	ents, err := os.ReadDir(s.outbox())
	if errors.Is(err, fs.ErrNotExist) {
		return claimed{}, false, nil
	}
	if err != nil {
		return claimed{}, false, err
	}
	var names []string
	for _, e := range ents {
		name := e.Name()
		if i := strings.Index(name, claimMark); i > 0 {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > staleClaim {
				_ = os.Rename(filepath.Join(s.outbox(), name), filepath.Join(s.outbox(), name[:i]))
				name = name[:i]
			} else {
				continue
			}
		}
		if strings.HasSuffix(name, pendingExt) {
			names = append(names, name)
		}
	}
	sort.Strings(names) // IDs start with the time
	for _, name := range names {
		path := filepath.Join(s.outbox(), name)
		b, err := os.ReadFile(path) // #nosec G304 -- our own outbox
		if err != nil {
			continue
		}
		var m message
		if json.Unmarshal(b, &m) != nil {
			_ = os.Remove(path) // unreadable: it can never be delivered
			continue
		}
		if m.Next.After(now) {
			continue
		}
		cpath := path + claimMark + randomHex(4)
		if os.Rename(path, cpath) != nil {
			continue
		}
		t := time.Now()
		_ = os.Chtimes(cpath, t, t)
		return claimed{m: m, path: path, cpath: cpath}, true, nil
	}
	return claimed{}, false, nil
}

// claimed is a message this process is delivering.
type claimed struct {
	m           message
	path, cpath string
}

// done removes a delivered, or abandoned, message.
func (c claimed) done() { _ = os.Remove(c.cpath) }

// release puts a message back for a later attempt. It writes the file
// under its pending name before removing the claim, so a crash in
// between leaves at worst one extra delivery, never a lost message.
func (c claimed) release(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := writeAtomic(c.path, b); err != nil {
		return err
	}
	return os.Remove(c.cpath)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// newID names a message so names sort by when they were made.
func newID(now time.Time) string { return fmt.Sprintf("%019d-%s", now.UnixNano(), randomHex(6)) }
