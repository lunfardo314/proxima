package txbuildercore_test

import (
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// TestLockRecognitionWithAliases gives EasyFL aliases to lock and constraint functions, as a
// library upgrade may, and checks that outputs are still recognised by the wallet and by the
// ledger parsers, while the decompiler shows the alias.
func TestLockRecognitionWithAliases(t *testing.T) {
	const upgrade = `{"functions": [
		{"sym": "sigLock",  "replace": true, "alias": "holderLock"},
		{"sym": "tagAlong", "replace": true, "alias": "feeLock"},
		{"sym": "timelock", "replace": true, "alias": "notBefore"}
	]}`
	plain := txbuildercoreLibFromGlobal(t)

	// the wallet library, from JSON as fetched from a node
	server := ledger.L(base.MaxSlot).Library.Clone()
	require.NoError(t, easyfl.UpgradeFromJSON(server, []byte(upgrade), ledger.GetEmbeddedFunctionResolver(server)))
	desc, err := easyfl.ReadLibraryFromJSON(easyfl.ToJSON(server, true, false))
	require.NoError(t, err)
	aliased, err := txbuildercore.NewLibrary(desc)
	require.NoError(t, err)
	require.Equal(t, server.LibraryHash(), aliased.LibraryHash())

	require.True(t, aliased.SameFunction("holderLock", txbuildercore.SigLockName))
	require.False(t, plain.SameFunction("holderLock", txbuildercore.SigLockName))

	holder := base.HolderID{1, 2, 3}
	sig, err := txbuildercore.NewSigLockOutput(aliased, 1_000_000, holder)
	require.NoError(t, err)
	tag, err := txbuildercore.NewTagAlongOutput(aliased, 1_000, base.ChainID{4, 5, 6}, holder)
	require.NoError(t, err)

	for _, lib := range []*txbuildercore.Library[any]{plain, aliased} {
		kind, err := lib.ClassifyLock(sig.Bytes(), holder)
		require.NoError(t, err)
		require.EqualValues(t, txbuildercore.LockKindSig, kind)
		kind, err = lib.ClassifyLock(tag.Bytes(), holder)
		require.NoError(t, err)
		require.EqualValues(t, txbuildercore.LockKindTagAlongSender, kind)

		class, err := txbuildercore.ClassifySpendable(lib, sig.Bytes(), 0, holder, 10, 5)
		require.NoError(t, err)
		require.EqualValues(t, txbuildercore.SpendSimple, class)
	}

	// the name in source and the one shown
	code, err := aliased.CompileExpression("holderLock")
	require.NoError(t, err)
	require.Equal(t, sig.MustConstraintAt(txbuildercore.ConstraintIndexLock), code)
	src, err := aliased.Decompile(code)
	require.NoError(t, err)
	require.Equal(t, "holderLock", src)

	// a ledger-side parser
	tl, err := ledger.TimelockFromBytesWithLib(ledger.NewTimelock(1337).Bytes(), &ledger.Library{Library: server})
	require.NoError(t, err)
	require.Equal(t, ledger.NewTimelock(1337), tl)
}
