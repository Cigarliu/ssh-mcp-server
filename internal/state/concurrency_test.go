package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReopenConnectionPragmasAndMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "本地 #100%.db")
	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.CreateProfile(ConnectionProfile{ID: "old", Host: "host"}))
	require.NoError(t, s.RecordHistory(HistoryEntry{ConnectionID: "old", Input: "legacy"}))
	_, err = s.db.Exec("ALTER TABLE execution_history DROP COLUMN instance_id")
	require.NoError(t, err)
	require.NoError(t, s.Close())
	s, err = Open(path)
	require.NoError(t, err)
	defer s.Close()
	s.db.SetMaxIdleConns(0)
	for i := 0; i < 3; i++ {
		for key, want := range map[string]int{"busy_timeout": 5000, "foreign_keys": 1} {
			var got int
			require.NoError(t, s.db.QueryRow("PRAGMA "+key).Scan(&got))
			require.Equal(t, want, got)
		}
	}
	require.Error(t, s.RecordHistory(HistoryEntry{ConnectionID: "unknown"}))
	history, err := s.ListHistory("old", 1)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, "legacy", history[0].Input)
	require.Empty(t, history[0].InstanceID)
	var version string
	require.NoError(t, s.db.QueryRow("SELECT sqlite_version()").Scan(&version))
	t.Log("SQLite", version)
}

func TestSeedConflictRollsBack(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	require.NoError(t, err)
	defer db.Close()
	p := ConnectionProfile{ID: "shared", Host: "a", Username: "u", Password: "not-in-errors"}
	require.NoError(t, db.SeedProfiles([]ConnectionProfile{p}))
	require.NoError(t, db.SeedProfiles([]ConnectionProfile{p}))
	p.Host = "b"
	err = db.SeedProfiles([]ConnectionProfile{{ID: "another"}, p})
	require.ErrorContains(t, err, "conflicts")
	require.NotContains(t, err.Error(), p.Password)
	_, err = db.GetProfile("another")
	require.ErrorIs(t, err, ErrProfileMissing)
	saved, err := db.GetProfile("shared")
	require.NoError(t, err)
	require.Equal(t, "a", saved.Host)
}

func TestMultiProcessState(t *testing.T) {
	workers, profiles, history := 4, 5, 20
	if os.Getenv("SSHMCP_STRESS") == "1" {
		workers, profiles, history = 20, 100, 5000
	}
	if path := os.Getenv("SSHMCP_CHILD_DB"); path != "" {
		id := os.Getenv("SSHMCP_CHILD_ID")
		s, err := Open(path)
		require.NoError(t, err)
		defer s.Close()
		hold, err := s.ReserveProfile("shared")
		if err == nil {
			require.NoError(t, s.CreateProfile(ConnectionProfile{ID: "shared", Host: id}))
			require.NoError(t, hold.Close())
		} else if !errors.Is(err, ErrProfileConflict) {
			t.Fatal(err)
		}
		for i := 0; i < profiles; i++ {
			require.NoError(t, s.CreateProfile(ConnectionProfile{ID: fmt.Sprintf("node-%s-%d", id, i), Host: id}))
		}
		for i := 0; i < history; i++ {
			require.NoError(t, s.RecordHistory(HistoryEntry{ConnectionID: "shared", Kind: "exec", Input: fmt.Sprintf("%s-%d", id, i), Output: "ok", State: "success"}))
		}
		return
	}
	path := filepath.Join(t.TempDir(), "state.db")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMultiProcessState$")
			cmd.Env = append(os.Environ(), "SSHMCP_CHILD_DB="+path, "SSHMCP_CHILD_ID="+strconv.Itoa(i))
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child %d: %v %s", i, err, output)
			}
		}()
	}
	wg.Wait()
	s, err := Open(path)
	require.NoError(t, err)
	defer s.Close()
	var count, distinct, instances int
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM connection_profiles").Scan(&count))
	require.Equal(t, workers*profiles+1, count)
	require.NoError(t, s.db.QueryRow("SELECT count(*),count(DISTINCT input),count(DISTINCT instance_id) FROM execution_history").Scan(&count, &distinct, &instances))
	require.Equal(t, workers*history, count)
	require.Equal(t, count, distinct)
	require.Equal(t, workers, instances)
	var check string
	require.NoError(t, s.db.QueryRow("PRAGMA integrity_check").Scan(&check))
	require.Equal(t, "ok", check)
	t.Logf("%d processes, %d independent profiles + 1 contested, %d distinct records, integrity %s", workers, workers*profiles, distinct, check)
}
