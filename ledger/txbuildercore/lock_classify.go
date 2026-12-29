package txbuildercore

import (
	"bytes"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/ledger/base"
)

// LockKind classifies an output's lock from the wallet's perspective.
// Computed purely from raw output bytes + the wallet library
type LockKind int

const (
	// LockKindOther covers any lock the classifier doesn't recognise
	// in the current wallet-side switch (chainLock, delegateLock,
	// tagAlong, stem, …). Callers wanting a finer classification can
	// extend this enum.
	LockKindOther = iota
	// LockKindSig — public sigLock bytecode. Holder lives in
	// index-values[0] of the output tuple.
	LockKindSig
	// LockKindSWDMaster — sendWithDeadline output where the wallet is
	// the master (reclaim path).
	LockKindSWDMaster
	// LockKindSWDTargetSig — sendWithDeadline output where the wallet
	// is the sigLock target (accept path). Set only when the lock's
	// targetType is SendWithDeadlineTargetSigLock (0x00).
	LockKindSWDTargetSig
	// LockKindTagAlongSender — tagAlong output where the wallet is the
	// sender (reclaim path). Whether the fee is actually reclaimable
	// depends on the slot, which this classifier does not take; use
	// ClassifySpendable for the window decision.
	LockKindTagAlongSender
)

// lock-symbol constants — duplicated wallet-side so this file has no
// ledger import. Values match ledger.SigLockName and
// ledger.SendWithDeadlineLockName.
const (
	lockSymSig = "sigLock"
	lockSymSWD = "sendWithDeadline"

	swdTargetTypeSigLock byte = 0x00
)

// ClassifyLock returns the lock kind of an output for the given
// wallet, computed from the output's index-values + lock bytes.
//
//	indexValuesBytes — raw bytes at output element index 1
//	                   (txbuildercore.ConstraintIndexIndexValues).
//	lockBytes        — raw bytes at output element index 2.
//	walletHolderID   — 32-byte holder ID (sigLock from wallet privkey).
//
// LockKindOther is returned both for unrecognised locks and for
// classification errors (malformed bytes, mismatched arg shapes).
// Callers that need a hard error path should classify themselves.
func (l *Library[any]) ClassifyLock(utxoBytes []byte, walletHolderID base.HolderID) (LockKind, error) {
	o, err := OutputFromBytes(utxoBytes)
	if err != nil {
		return LockKindOther, err
	}
	lockBin, err := o.ConstraintAt(ConstraintIndexLock)
	if err != nil {
		return LockKindOther, err
	}
	sym, _, args, err := l.ParseBytecodeOneLevel(lockBin)
	if err != nil {
		return LockKindOther, err
	}
	switch {
	case l.SameFunction(sym, lockSymSig):
		return LockKindSig, nil

	case l.SameFunction(sym, lockSymSWD):
		indexValuesBin := o.MustConstraintAt(1)
		// SWD lock-arg shape: (targetType:1, acceptanceSlots:u32, cleanupSlots:u32).
		// Master + Target IDs live in index-values[0] / [1].
		indexValues, err := DecodeIndexValuesTuple(indexValuesBin)
		// target (index value 1) is a 32-byte holderID (sigLock) or 24-byte chainID (chainLock)
		if err != nil || len(indexValues) < 2 || len(indexValues[0]) != 32 ||
			(len(indexValues[1]) != 32 && len(indexValues[1]) != base.ChainIDLength) {
			return LockKindOther, nil
		}
		if bytes.Equal(indexValues[0], walletHolderID[:]) {
			return LockKindSWDMaster, nil
		}
		// Otherwise check if it is a target.
		// Confirm the target side is sigLock-flavoured (chainLock targets need a separate flow).
		if len(args) >= 1 {
			tt := easyfl.StripDataPrefix(args[0])
			if len(tt) == 1 && tt[0] == swdTargetTypeSigLock && bytes.Equal(indexValues[1], walletHolderID[:]) {
				return LockKindSWDTargetSig, nil
			}
		}
		return LockKindOther, nil

	case l.SameFunction(sym, TagAlongLockName):
		// tagAlong index values: [senderID(32), targetSequencerID(24)].
		// Only the sender side is wallet-classifiable — the target is a
		// chainID and consuming it needs the sequencer's chain input.
		indexValues, err := DecodeIndexValuesTuple(o.MustConstraintAt(ConstraintIndexIndexValues))
		if err != nil || len(indexValues) < 2 || len(indexValues[0]) != 32 {
			return LockKindOther, nil
		}
		if bytes.Equal(indexValues[0], walletHolderID[:]) {
			return LockKindTagAlongSender, nil
		}
		return LockKindOther, nil
	}
	return LockKindOther, nil
}
