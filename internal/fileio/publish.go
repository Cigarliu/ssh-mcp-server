// Package fileio coordinates local writers. Lock files must have a stable inode:
// never remove one on unlock, since a second process may already be waiting.
package fileio

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
)

func Lock(name string, wait time.Duration) (io.Closer, error) {
	l := flock.New(name)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 10*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("lock unavailable")
	}
	return l, nil
}

// Publish stages on the destination filesystem. Link is an atomic no-clobber
// operation even when another process wins between staging and publication.
func Publish(root *os.Root, name string, mode os.FileMode, replace bool, write func(*os.File) error) error {
	temp := filepath.Join(filepath.Dir(name), ".sshmcp-"+uuid.NewString()+".tmp")
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	err = write(f)
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if replace {
		return root.Rename(temp, name)
	}
	return root.Link(temp, name)
}

func WriteConfig(name string, data []byte, replace bool) error {
	root, err := os.OpenRoot(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer root.Close()
	return Publish(root, filepath.Base(name), 0600, replace, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}
