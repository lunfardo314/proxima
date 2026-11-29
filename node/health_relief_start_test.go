package node

import (
	"testing"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// TestHealthReliefBeforeLedger reads a health_relief section the way Start does, first thing,
// before the ledger library is initialised: the window is installed and nothing reads the ledger.
// Reading it there once panicked with "ledger library cache not initialized".
func TestHealthReliefBeforeLedger(t *testing.T) {
	ledger.ResetForTesting()
	viper.Set("health_relief.from_slot", 1000)
	viper.Set("health_relief.to_slot", 2000)
	viper.Set("health_relief.numerator", 1)
	viper.Set("health_relief.denominator", 3)
	t.Cleanup(viper.Reset)

	p := &ProximaNode{Global: global.NewDefault()}
	require.NotPanics(t, p.readInHealthRelief)

	fromSlot, toSlot, fraction, ok := global.HealthRelief()
	require.True(t, ok)
	require.EqualValues(t, 1000, fromSlot)
	require.EqualValues(t, 2000, toSlot)
	require.Equal(t, global.Fraction{Numerator: 1, Denominator: 3}, fraction)
}
