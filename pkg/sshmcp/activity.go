package sshmcp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// A shared lock represents one or more live connections, without heartbeat
// writes. The OS releases it even after an IDE crashes. Never delete a lock.
func (sm *SessionManager) activityPath(id string) string {
	return filepath.Join(sm.config.LockBase+".locks", fmt.Sprintf("%x.active", sha256.Sum256([]byte(id))))
}

func (sm *SessionManager) announce(id string) (io.Closer, error) {
	if sm.config.LockBase == "" {
		return nil, nil
	}
	name := sm.activityPath(id)
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return nil, err
	}
	lock := flock.New(name)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ok, err := lock.TryRLockContext(ctx, 10*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("activity registration timed out")
	}
	return lock, nil
}

func (sm *SessionManager) SharedActivity(id string) (bool, error) {
	if sm.config.LockBase == "" {
		return sm.AliasExists(id), nil
	}
	name := sm.activityPath(id)
	if _, e := os.Stat(name); os.IsNotExist(e) {
		return false, nil
	} else if e != nil {
		return false, e
	}
	lock := flock.New(name)
	free, e := lock.TryLock()
	if e != nil {
		return false, e
	}
	defer lock.Close()
	return !free, nil
}
