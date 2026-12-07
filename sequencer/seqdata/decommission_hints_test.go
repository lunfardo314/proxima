package seqdata

import (
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// The decommissioning hints (kb/seq_decommission.md) are optional keys: absent they leave the
// bytes of existing sequencer data unchanged, set they survive a round trip through the UTXO
// bytes, and Clone gives the copy its own chain ID.
func TestDecommissionHintsRoundTrip(t *testing.T) {
	plain := New().SetName("a").SetMinimumFee(5)
	require.Equal(t, `{"fee":5,"name":"a"}`, string(plain.Bytes()), "absent hints must not be serialised")

	alt := base.RandomChainID()
	set := plain.Clone().SetDecommissioning(true).SetAlternativeTarget(&alt)
	back, err := FromBytes(set.Bytes())
	require.NoError(t, err)
	require.True(t, back.IsDecommissioning())
	require.NotNil(t, back.AlternativeTarget())
	require.Equal(t, alt, *back.AlternativeTarget())
	require.Empty(t, back.UnknownKeys(), "both keys are known to this build")
	require.Equal(t, set.Bytes(), back.Bytes())

	cp := set.Clone()
	cp.AltTarget[0] ^= 0xff
	require.Equal(t, alt, *set.AlternativeTarget(), "Clone must not share the chain ID")

	cleared := set.Clone().SetDecommissioning(false).SetAlternativeTarget(nil)
	require.Equal(t, plain.Bytes(), cleared.Bytes())
}
