package fileio

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPublishFailurePreservesTarget(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	require.NoError(t, root.WriteFile("final", []byte("original"), 0600))
	interrupted := errors.New("interrupted")
	err = Publish(root, "final", 0600, true, func(f *os.File) error {
		if _, err := f.WriteString("partial"); err != nil {
			return err
		}
		return interrupted
	})
	require.ErrorIs(t, err, interrupted)
	data, err := root.ReadFile("final")
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
	list, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, list, 1)
}

func TestPublishLosesNoReplaceRace(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	err = Publish(root, "final", 0600, false, func(f *os.File) error {
		if _, err := f.WriteString("old"); err != nil {
			return err
		}
		return WriteConfig(filepath.Join(dir, "final"), []byte("winner"), false)
	})
	require.ErrorIs(t, err, os.ErrExist)
	data, err := root.ReadFile("final")
	require.NoError(t, err)
	require.Equal(t, "winner", string(data))
}
