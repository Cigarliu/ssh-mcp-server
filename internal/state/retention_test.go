package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHistoryLimits(t *testing.T) {
	s, e := Open(filepath.Join(t.TempDir(), "db"))
	require.NoError(t, e)
	defer s.Close()
	require.NoError(t, s.CreateProfile(ConnectionProfile{ID: "abc", Description: "qa"}))
	add := func(at time.Time) {
		require.NoError(t, s.RecordHistory(HistoryEntry{ConnectionID: "abc", Input: "a", Output: "abc", Kind: "exec", CreatedAt: at}))
	}
	s.ConfigureHistory(3, 2, 0, false)
	add(time.Now().Add(-100 * time.Hour))
	records, e := s.ListHistory("abc", 9)
	require.NoError(t, e)
	require.Empty(t, records)
	for i := 0; i < 9; i++ {
		add(time.Now())
	}
	records, e = s.ListHistory("abc", 9)
	require.NoError(t, e)
	require.Len(t, records, 3)
	next, e := s.HistoryPage("abc", 3, records[0].ID, records[0].InstanceID)
	require.NoError(t, e)
	require.Len(t, next, 2)
	s.ConfigureHistory(0, 0, 8, false)
	add(time.Now())
	s.ConfigureHistory(0, 0, 0, true)
	add(time.Now())
	records, e = s.ListHistory("abc", 9)
	require.NoError(t, e)
	require.Len(t, records, 2)
}
