package terminal

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/uuid"
)

type Entry struct {
	ID           string
	ConnectionID string
	Transport    string
	Profile      string
	Session      *Session
	Close        func() error
	Resize       func(width, height int) error
}

type Registry struct {
	mu          sync.RWMutex
	entries     map[string]*Entry
	transitions sync.Map // connection ID -> completion channel
}

func NewRegistry() *Registry {
	return &Registry{entries: make(map[string]*Entry)}
}

// LockConnection serializes find/create/register and close for one live
// connection. Other connections can still open terminals during a slow PTY request.
func (r *Registry) LockConnection(ctx context.Context, id string) (func(), error) {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		prior, busy := r.transitions.LoadOrStore(id, done)
		if !busy {
			return func() { r.transitions.Delete(id); close(done) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-prior.(chan struct{}):
		}
	}
}

func (r *Registry) Register(connectionID, transport, profile string, session *Session, closeFn func() error, resizeFn func(int, int) error) *Entry {
	entry := &Entry{
		ID:           "t-" + uuid.NewString()[:8],
		ConnectionID: connectionID,
		Transport:    transport,
		Profile:      profile,
		Session:      session,
		Close:        closeFn,
		Resize:       resizeFn,
	}
	r.mu.Lock()
	r.entries[entry.ID] = entry
	r.mu.Unlock()
	return entry
}

func (r *Registry) Get(id string) (*Entry, error) {
	r.mu.RLock()
	entry := r.entries[id]
	r.mu.RUnlock()
	if entry == nil {
		return nil, fmt.Errorf("terminal session %q not found", id)
	}
	return entry, nil
}

func (r *Registry) FindByConnection(connectionID string) *Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, entry := range r.entries {
		if entry.ConnectionID == connectionID {
			return entry
		}
	}
	return nil
}

func (r *Registry) Close(id string) error {
	r.mu.Lock()
	entry := r.entries[id]
	if entry != nil {
		delete(r.entries, id)
	}
	r.mu.Unlock()
	if entry == nil {
		return fmt.Errorf("terminal session %q not found", id)
	}
	entry.Session.Close()
	if entry.Close != nil {
		return entry.Close()
	}
	return nil
}

func (r *Registry) RemoveByConnection(connectionID string) {
	r.mu.Lock()
	for id, entry := range r.entries {
		if entry.ConnectionID == connectionID {
			entry.Session.Close()
			delete(r.entries, id)
		}
	}
	r.mu.Unlock()
}
