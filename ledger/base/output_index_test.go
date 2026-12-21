package base

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An output index is valid under the number of produced outputs, the same bound in every way an
// output ID is made: from its parts, from bytes and from the dashed string.
func TestOutputIDIndexBound(t *testing.T) {
	for _, maxIdx := range []byte{0, 1, 254, 255} {
		txid := RandomTransactionID(true, maxIdx, T(10, 1))
		require.Equal(t, int(maxIdx)+1, txid.NumProducedOutputs())

		oid, err := NewOutputID(txid, maxIdx)
		require.NoError(t, err)
		require.True(t, oid.Valid())
		_, err = OutputIDFromBytes(oid[:])
		require.NoError(t, err)

		if maxIdx == 255 {
			continue // every index is valid
		}
		_, err = NewOutputID(txid, maxIdx+1)
		require.Error(t, err)
		_, err = OutputIDFromBytes(append(append([]byte{}, txid[:]...), maxIdx+1))
		require.Error(t, err)
	}
}

// A dashed output ID whose index is out of range is an error, not a panic.
func TestOutputIDFromStringDashedIndexOutOfRange(t *testing.T) {
	oid := MustNewOutputID(RandomTransactionID(true, 1, T(10, 1)), 1)
	s := oid.StringDashed()
	back, err := OutputIDFromStringDashed(s)
	require.NoError(t, err)
	require.Equal(t, oid, back)

	for _, idx := range []string{"2", "3", "255"} {
		_, err = OutputIDFromStringDashed(s[:len(s)-1] + idx)
		require.Error(t, err)
	}
}

// TransactionHash is the whole hash part of the ID, all 26 bytes to its end.
func TestTransactionHashWhole(t *testing.T) {
	txid := RandomTransactionID(true, 1, T(10, 1))
	h := txid.TransactionHash()
	require.Equal(t, txid[len(txid)-TransactionHashLength:], h[:])
}
