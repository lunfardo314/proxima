package txstore

import (
	"path/filepath"
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// The oracle data of a branch sits beside its transaction, under txid || 'O': it is read back by
// branch, a second write leaves the first in place, and the scans of the store by slot still see
// only transactions.
func TestOracleDataInSimpleStore(t *testing.T) {
	s := NewSimpleTxBytesStore(common.NewInMemoryKVStore())
	branch := base.RandomTransactionID(true, 0, base.T(100, 0))
	other := base.RandomTransactionID(false, 1, base.T(100, 5))
	_, err := s.PersistTxBytes([]byte{1}, branch)
	require.NoError(t, err)
	_, err = s.PersistTxBytes([]byte{2}, other)
	require.NoError(t, err)

	require.Nil(t, s.GetOracleData(&branch))
	require.NoError(t, s.PersistOracleDataBatch(map[base.TransactionID][]byte{branch: {0xAA}}))
	require.Equal(t, []byte{0xAA}, s.GetOracleData(&branch))
	require.NoError(t, s.PersistOracleDataBatch(map[base.TransactionID][]byte{branch: {0xBB}}))
	require.Equal(t, []byte{0xAA}, s.GetOracleData(&branch), "an existing entry is not overwritten")

	require.Equal(t, []byte{1}, s.GetTxBytes(&branch), "the transaction is untouched")
	require.Equal(t, []base.TransactionID{branch}, BranchesInSlot(s, 100))
}

// On the day stores the oracle data goes to the store of the branch's slot.
func TestOracleDataInDayStores(t *testing.T) {
	d, err := OpenBadgerDayStores(filepath.Join(t.TempDir(), "txstores"), "", 0, nil)
	require.NoError(t, err)
	defer d.Close()

	b1 := base.RandomTransactionID(true, 0, base.T(9000, 0))
	b2 := base.RandomTransactionID(true, 0, base.T(20000, 0))
	require.NoError(t, d.PersistOracleDataBatch(map[base.TransactionID][]byte{b1: {1}, b2: {2}}))
	require.Equal(t, []byte{1}, d.GetOracleData(&b1))
	require.Equal(t, []byte{2}, d.GetOracleData(&b2))
	missing := base.RandomTransactionID(true, 0, base.T(30000, 0))
	require.Nil(t, d.GetOracleData(&missing))
}
