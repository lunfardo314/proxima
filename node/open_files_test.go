//go:build linux

package node

import (
	"fmt"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCheckOpenFiles checks when the watch warns and when it stops the node, for a limit where the
// reserve is the fixed one and for a small limit where it is a tenth.
func TestCheckOpenFiles(t *testing.T) {
	for _, c := range []struct {
		open, limit int
		warn, stop  bool
	}{
		{6_000, 65_536, false, false},
		{52_428, 65_536, true, false},
		{63_535, 65_536, true, false},
		{63_536, 65_536, true, true},
		{65_536, 65_536, true, true},
		{700, 1024, false, false},
		{900, 1024, true, false},
		{922, 1024, true, true},
	} {
		warn, stop := checkOpenFiles(c.open, c.limit)
		require.Equal(t, c.warn, warn, "%+v", c)
		require.Equal(t, c.stop, stop, "%+v", c)
	}
}

// TestCheckDiskSpace checks when the watch warns and when it stops the node, a full disk included.
func TestCheckDiskSpace(t *testing.T) {
	for _, c := range []struct {
		availableGB float64
		warn, stop  bool
	}{{500, false, false}, {9.9, true, false}, {2, true, false}, {1.99, true, true}, {0, true, true}} {
		warn, stop := checkDiskSpace(c.availableGB)
		require.Equal(t, c.warn, warn, "%+v", c)
		require.Equal(t, c.stop, stop, "%+v", c)
	}
}

// TestNumOpenFiles checks the count and the limit read from /proc: opening files raises the count
// by as many.
func TestNumOpenFiles(t *testing.T) {
	limit := maxOpenFiles()
	require.Greater(t, limit, 0)
	before, err := numOpenFiles(limit)
	require.NoError(t, err)
	for range 50 {
		f, err := os.Open(os.DevNull)
		require.NoError(t, err)
		defer f.Close()
	}
	after, err := numOpenFiles(limit)
	require.NoError(t, err)
	// not exact: the test runtime may open or close a descriptor meanwhile
	require.InDelta(t, before+50, after, 5)
}

// TestNumMemoryMappings checks that the count of memory mappings grows with the mappings made.
func TestNumMemoryMappings(t *testing.T) {
	before, err := numMemoryMappings()
	require.NoError(t, err)
	require.Greater(t, before, 0)
	require.Greater(t, maxMemoryMappings(), before)
	f, err := os.Open(os.Args[0])
	require.NoError(t, err)
	defer f.Close()
	for range 50 {
		// the same page of the same file each time, so that the system cannot merge the mappings
		m, err := syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
		require.NoError(t, err)
		defer func() { _ = syscall.Munmap(m) }()
	}
	after, err := numMemoryMappings()
	require.NoError(t, err)
	require.InDelta(t, before+50, after, 10)
}

// TestOpenFilesHint checks that the hint is given for the open files limit only, also when the
// error arrives as text, as from Badger.
func TestOpenFilesHint(t *testing.T) {
	err := &os.PathError{Op: "open", Path: "x.sst", Err: syscall.EMFILE}
	require.Contains(t, openFilesHint(fmt.Errorf("while opening: %v", err)), "LimitNOFILE")
	require.Empty(t, openFilesHint(os.ErrNotExist))
}
