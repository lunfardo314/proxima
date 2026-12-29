//go:build linux

package snapshot_restore

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/dgraph-io/badger/v4"
	"github.com/stretchr/testify/require"
)

// TestDBKeptAtOpenFileLimit checks that a healthy database which cannot be opened because the
// process is out of file descriptors is not taken for a corrupted one and deleted. The limit is
// lowered in a child process, not in the process of the other tests.
func TestDBKeptAtOpenFileLimit(t *testing.T) {
	const childEnv = "PROXIMA_TEST_DB_KEPT_CHILD"
	if dbPath := os.Getenv(childEnv); dbPath != "" {
		entries, err := os.ReadDir("/proc/self/fd")
		require.NoError(t, err)
		var limit syscall.Rlimit
		require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit))
		limit.Cur = uint64(len(entries)) + 2 // fewer than the DB needs
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit))
		deleted, err := CheckAndDeleteCorruptedDB(dbPath, nil)
		require.False(t, deleted)
		require.ErrorContains(t, err, syscall.EMFILE.Error())
		return
	}
	dbPath := filepath.Join(t.TempDir(), "db")
	db, err := badger.Open(badger.DefaultOptions(dbPath).WithLogger(nil))
	require.NoError(t, err)
	require.NoError(t, db.Update(func(txn *badger.Txn) error { return txn.Set([]byte("k"), []byte("v")) }))
	require.NoError(t, db.Close())

	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), childEnv+"="+dbPath)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "child process:\n%s", out)
	require.DirExists(t, dbPath)
}
