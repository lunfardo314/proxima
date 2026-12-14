package server

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// The prefix cache resolves a sequencer's 8-byte prefix against a real state: the genesis state's
// bootstrap sequencer. The resolution reads outputs of the reader it iterates, so it must not hold
// the reader's lock while reading; a deadlock there fails this test by its timeout.
func TestPrefixCacheResolve(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	store := common.NewInMemoryKVStore()
	bootstrapID, root := multistate.InitStateStoreFromGlobals(store)
	rdr := multistate.MakeSugared(multistate.MustNewReadable(store, root))

	var c prefixCache
	done := make(chan struct{})
	go func() {
		defer close(done)
		got, err := c.resolve(oracle.PrefixOf(bootstrapID), rdr)
		require.NoError(t, err)
		require.Equal(t, bootstrapID, got)
		// from the cache now, the state not read
		got, err = c.resolve(oracle.PrefixOf(bootstrapID), multistate.SugaredStateReader{})
		require.NoError(t, err)
		require.Equal(t, bootstrapID, got)

		_, err = c.resolve(oracle.Prefix{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, rdr)
		require.Error(t, err, "a prefix of no sequencer chain does not resolve")
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("prefix resolution deadlocked")
	}
}
