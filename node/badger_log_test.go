package node

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// TestBadgerLog checks that warnings and errors of Badger reach the node log with the name of the
// database, a repeating message once, and info lines
// and the hints about the cache size not at all.
func TestBadgerLog(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	b := newBadgerLog(zap.New(core).Sugar(), "db1")
	for i := range 10 {
		b.Warningf("compaction %d failed\n", i)
	}
	b.Errorf("flush failed: %s", "disk")
	// the two formats as in Badger's monitorCache
	b.Warningf("%s might be too small. Metrics: %s\n", "Block cache", "hit-ratio: 0.05")
	b.Warningf("Cache life expectancy (in seconds): %+v\n", 1)
	b.Infof("all tables opened")
	b.Debugf("compacted")

	entries := logs.All()
	require.Len(t, entries, 2)
	require.Equal(t, "[badger db1] compaction 0 failed", entries[0].Message)
	require.Equal(t, zap.WarnLevel, entries[0].Level)
	require.Equal(t, "[badger db1] flush failed: disk", entries[1].Message)
	require.Equal(t, zap.ErrorLevel, entries[1].Level)
}
