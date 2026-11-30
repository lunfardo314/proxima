package transaction

import (
	"crypto/ed25519"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/lunfardo314/easyfl/easyfl_util"
	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/set256"
	"github.com/lunfardo314/proxima/util/vrf"
	"github.com/lunfardo314/unitrie/common"
	"golang.org/x/crypto/blake2b"
)

// IsPartialContext if true, it means consumed UTXOs are not available (yet)
func (tx *Transaction) IsPartialContext() bool {
	return len(tx.MustBytesAtPath(ledger.PathToConsumedOutputs)) == 0
}

// SetFullContext promotes the transaction from partial to full context by loading its
// consumed UTXO bytes via the supplied loader and rebuilding the tuple tree.
//
// Safe to call concurrently and/or multiple times: the setup runs exactly once (guarded
// by a sync.Once on the Transaction); all subsequent or concurrent callers block briefly
// on the Once and then observe the already-populated tree, returning the first call's
// error (if any). The loader from the first winning caller is the one actually invoked —
// this is fine because consumed outputs are determined solely by input OutputIDs, which
// are immutable on the transaction, so all valid loaders produce the same result.
func (tx *Transaction) SetFullContext(inputLoaderByIndex func(i byte) ([]byte, error)) error {
	tx.fullContextOnce.Do(func() {
		tx.fullContextErr = tx.setFullContextLocked(inputLoaderByIndex)
	})
	return tx.fullContextErr
}

// setFullContextLocked is the actual setup. Runs at most once per Transaction, invoked
// from inside fullContextOnce.Do.
func (tx *Transaction) setFullContextLocked(inputLoaderByIndex func(i byte) ([]byte, error)) error {
	consumedUTXOs := tuples.EmptyTupleEditable(256)
	n := tx.NumInputs()
	for i := 0; i < n; i++ {
		b, err := inputLoaderByIndex(byte(i))
		if err != nil {
			return fmt.Errorf("tx.SetFullContext: '%v'", err)
		}
		if b == nil {
			return fmt.Errorf("tx.SetFullContext: cannot get consumed output at input index %d", i)
		}
		consumedUTXOs.MustPush(b)
	}
	txTree, err := tx.Subtree(ledger.PathToRawTransaction)
	util.AssertNoError(err, "tx.Subtree([]byte{ledger.TransactionTuple})")

	// index 0 for transaction, index 1 for consumed outputs.
	// Publish atomically: concurrent readers (gossip, other attachers) may be reading the
	// partial tree via tx.tree() while this promotion runs.
	tx.treePtr.Store(tuples.TreeFromTreesReadOnly(txTree, tuples.MakeTupleFromSerializableElements(consumedUTXOs).AsTree()))
	util.Assertf(!tx.IsPartialContext(), "tx.SetFullContext: full context expected")

	return nil
}

func (tx *Transaction) SetFullContextWithFetch(fetchOutput func(oid base.OutputID) ([]byte, bool)) error {
	return tx.SetFullContext(func(i byte) ([]byte, error) {
		oid, err := tx.InputAt(i)
		if err != nil {
			return nil, err
		}
		b, ok := fetchOutput(oid)
		if !ok {
			return nil, fmt.Errorf("output %s has not been found", oid.StringShort())
		}
		return b, nil
	})
}

// Bytes return raw transaction bytes
func (tx *Transaction) Bytes() []byte {
	return tx.MustBytesAtPath(ledger.PathToRawTransaction)
}

// ID returns transaction ID
func (tx *Transaction) ID() base.TransactionID {
	return tx.txid
}

// IDString returns human-readable form of the transaction ID (dashed form).
func (tx *Transaction) IDString() string {
	return tx.txid.String()
}

// IDShortString returns shortened human-readable form of the transaction ID (dashed form).
func (tx *Transaction) IDShortString() string {
	return tx.txid.StringShort()
}

// IDVeryShortString returns very short human-readable form of the transaction ID (dashed form).
func (tx *Transaction) IDVeryShortString() string {
	return tx.txid.StringVeryShort()
}

// IDStringHex returns hex encoded bytes of the raw txid bytes
func (tx *Transaction) IDStringHex() string {
	id := tx.ID()
	return id.StringHex()
}

// Slot - slot if the transaction timestamp
func (tx *Transaction) Slot() uint32 {
	return tx.timestamp.Slot
}

func (tx *Transaction) Signature() (*base.Signature, error) {
	sigBytes, err := tx.BytesAtPath(ledger.PathToSignature)
	if err != nil {
		return nil, fmt.Errorf("tx.Signature: %v", err)
	}
	ret, err := base.SignatureFromBytes(sigBytes)
	if err != nil {
		return nil, fmt.Errorf("tx.Signature: %v", err)
	}
	return ret, nil
}

// VerifySignature checks the transaction's signature over its ID with Go's ed25519, no EasyFL and
// no library needed, and returns it. The ID does not cover the signature, so parsing alone does not
// show that the bytes carry a valid one.
func (tx *Transaction) VerifySignature() (*base.Signature, error) {
	sig, err := tx.Signature()
	if err != nil {
		return nil, err
	}
	if sig.SignatureType != base.SignatureTypeED25519 {
		return nil, fmt.Errorf("unsupported signature type %d", sig.SignatureType)
	}
	if !ed25519.Verify(sig.MustPubicKeyED25519(), tx.txid[:], sig.MustSignatureDataED25519()) {
		return nil, fmt.Errorf("invalid transaction signature")
	}
	return sig, nil
}

// SequencerTransactionData returns nil it is not a sequencer milestone
func (tx *Transaction) SequencerTransactionData() *ledger.SequencerTransactionData {
	return tx.sequencerTransactionData
}

func (tx *Transaction) ExplicitBaseline() (base.TransactionID, bool) {
	data := tx.MustBytesAtPath(ledger.PathToExplicitBaseline)
	if len(data) == 0 {
		return base.TransactionID{}, false
	}
	ret, err := base.TransactionIDFromBytes(data)
	util.AssertNoError(err)
	return ret, true
}

func (tx *Transaction) IsSequencerTransaction() bool {
	return tx.txid.IsSequencerTransaction()
}

func (tx *Transaction) IsBranchTransaction() bool {
	return tx.txid.IsSequencerTransaction() && tx.timestamp.Tick == 0
}

// IsMiningTransaction recognizes a fair-launch mine-chain transit by its fixed
// structure: non-sequencer, exactly 1 input and 3
// produced outputs, with the mine chain continuing on produced output 0 (its
// chain constraint carries MineChainID). Used to exempt mining transactions
// from the sender-known-in-LRB spam filter: a miner's holder ID need not
// already own outputs on the ledger.
//
// Runs on transactions that passed stage-1 parse only, i.e. on bytes from the
// wire whose inner tuples may be malformed, so it must never panic: any shape
// that does not parse is simply not a mining transaction.
func (tx *Transaction) IsMiningTransaction() bool {
	if tx.IsSequencerTransaction() {
		return false
	}
	if n, err := tx.NumElementsAtPath(ledger.PathToInputIDs); err != nil || n != 1 {
		return false
	}
	// by role, not by output count: from library upgrade 6 the outputs are free
	// (kb/library_upgrade6_mining.md), and a transit not recognised here would escape
	// every mining gate
	o, err := tx.ProducedOutputAt(0)
	if err != nil {
		return false
	}
	cc := o.ChainConstraint()
	return cc != nil && cc.ChainID == base.MineChainID
}

// MineSuccessorIsPlain reports whether the successor of a mine transit (output 0)
// carries exactly the elements mineLock computes: amounts, index values, the lock
// and the chain constraint. Node policy, not a validity rule: anything more on the
// successor would run on every later transit, so the node neither relays nor
// includes such a transit (kb/library_upgrade5.md makes it a ledger rule).
func (tx *Transaction) MineSuccessorIsPlain() bool {
	o, err := tx.ProducedOutputAt(0)
	return err == nil && o.NumConstraints() == int(ledger.ConstraintIndexChain)+1
}

// MinePayoutOption is the payout option a mine transit declares on its
// successor's mine lock (txbuildercore.MinePayoutOpening and so on), read off
// the lock bytes with the library of the transit's slot. ok is false when the
// successor carries no readable mine lock. Like IsMiningTransaction it runs on
// stage-1 bytes and must not panic; the covenant is what validates the option.
func (tx *Transaction) MinePayoutOption() (option uint64, ok bool) {
	o, err := tx.ProducedOutputAt(0)
	if err != nil {
		return 0, false
	}
	lockBin, err := o.At(int(ledger.ConstraintIndexLock))
	if err != nil {
		return 0, false
	}
	ml, err := ledger.MineLockFromBytesWithLib(lockBin, ledger.L(tx.Timestamp().Slot))
	if err != nil {
		return 0, false
	}
	return ml.O, true
}

// MineVRFOutput is the VRF output of a mine transit, derived from the proof in
// the mine input's lock unlock parameters. The proof is decoded, not verified,
// so the value is the one the covenant will test but its genuineness is
// established only by vrfVerify at full validation. ok is false when the unlock
// parameters do not have the proof || nonce shape. Like IsMiningTransaction it
// runs on stage-1 bytes and must not panic.
func (tx *Transaction) MineVRFOutput() (beta []byte, ok bool) {
	unlock, err := tx.UnlockParameters(0, ledger.ConstraintIndexLock)
	if err != nil || len(unlock) != txbuildercore.MineUnlockParamsLen {
		return nil, false
	}
	beta, err = vrf.ProofToHash(unlock[:txbuildercore.MineVRFProofLen])
	if err != nil {
		return nil, false
	}
	return beta, true
}

// MineWorkIsTxID reports whether the transit's proof of work is its transaction ID,
// as from the transaction version of library upgrade 6 on, rather than a VRF output
// (kb/library_upgrade6_mining.md).
func (tx *Transaction) MineWorkIsTxID() bool {
	return tx.Version() >= txbuildercore.TxVersionSignerBoundID
}

// MineProofOfWork64 is the mine transit's proof-of-work value as mineLock
// reads it: the last 8 bytes, big-endian, of the transaction ID (_mineWork64) when
// MineWorkIsTxID, else of the VRF output (_mineBeta64).
func (tx *Transaction) MineProofOfWork64() (v uint64, ok bool) {
	if tx.MineWorkIsTxID() {
		return binary.BigEndian.Uint64(tx.txid[base.TransactionIDLength-8:]), true
	}
	beta, ok := tx.MineVRFOutput()
	if !ok {
		return 0, false
	}
	return binary.BigEndian.Uint64(beta[len(beta)-8:]), true
}

// MineSolutionKey orders the transits of one predecessor whose work is their
// transaction ID: compared as bytes, the smaller key is the better solution. The
// older successor slot first, then the smaller work value, then the remaining hash
// bytes of the ID, so the order is complete: only 64 - K bits of the work tell
// qualifying solutions apart. Not for VRF transits.
func (tx *Transaction) MineSolutionKey() []byte {
	ret := make([]byte, 0, 4+8+base.TransactionIDLength)
	ret = binary.BigEndian.AppendUint32(ret, tx.Slot())
	ret = append(ret, tx.txid[base.TransactionIDLength-8:]...)
	return append(ret, tx.txid[base.LedgerTimeByteLength+1:base.TransactionIDLength-8]...)
}

func (tx *Transaction) StemOutputData() *ledger.StemLock {
	if tx.sequencerTransactionData != nil {
		return tx.sequencerTransactionData.StemOutputData
	}
	return nil
}

func (tx *Transaction) SequencerOutput() *ledger.OutputWithID {
	util.Assertf(tx.IsSequencerTransaction(), "tx.IsSequencerTransaction()")
	return tx.MustProducedOutputWithIDAt(tx.SequencerTransactionData().SequencerOutputIndex)
}

func (tx *Transaction) StemOutput() *ledger.OutputWithID {
	util.Assertf(tx.IsBranchTransaction(), "tx.IsBranchTransaction()")
	return tx.MustProducedOutputWithIDAt(tx.SequencerTransactionData().StemOutputIndex)
}

// StemPredecessor returns the predecessor branch a branch names in its stem output. It reads the
// outputs only, so it works on a parsed transaction without its sequencer data scanned.
func (tx *Transaction) StemPredecessor() (ret base.TransactionID, ok bool) {
	if !tx.IsBranchTransaction() {
		return
	}
	tx.ForEachProducedOutput(func(_ byte, o *ledger.Output, _ base.OutputID) bool {
		if stem, isStem := o.StemLock(); isStem {
			ret, ok = stem.PredecessorOutputID.TransactionID(), true
			return false
		}
		return true
	})
	return
}

func (tx *Transaction) Timestamp() base.LedgerTime {
	return tx.timestamp
}

// Version returns the TxVersion uint16 from the transaction tuple
func (tx *Transaction) Version() uint16 {
	return binary.BigEndian.Uint16(tx.MustBytesAtPath(ledger.PathToTxVersion))
}

func (tx *Transaction) TimestampTime() time.Time {
	return ledger.ClockTime(tx.timestamp)
}

func (tx *Transaction) TotalAmount() uint64 {
	return uint64(tx.producedAmountTotals[0])
}

func (tx *Transaction) NumProducedOutputs() int {
	return tx.MustNumElementsAtPath(ledger.PathToProducedOutputs)
}

func (tx *Transaction) NumInputs() int {
	return tx.MustNumElementsAtPath(ledger.PathToInputIDs)
}

func (tx *Transaction) NumEndorsements() int {
	return tx.MustNumElementsAtPath(ledger.PathToEndorsements)
}

func (tx *Transaction) MustOutputDataAt(idx byte) []byte {
	return tx.MustBytesAtPath(easyfl_util.Concat(ledger.PathToProducedOutputs, idx))
}

func (tx *Transaction) MustProducedOutputAt(idx byte) *ledger.Output {
	ret, err := ledger.OutputFromBytesWithLib(tx.MustOutputDataAt(idx), tx.Library)
	util.AssertNoError(err)
	return ret
}

func (tx *Transaction) ProducedOutputAt(idx byte) (*ledger.Output, error) {
	if int(idx) >= tx.NumProducedOutputs() {
		return nil, fmt.Errorf("ProducedOutputAt: wrong output index %d", idx)
	}
	out, err := ledger.OutputFromBytesWithLib(tx.MustOutputDataAt(idx), tx.Library)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (tx *Transaction) ProducedOutputWithIDAt(idx byte) (*ledger.OutputWithID, error) {
	ret, err := tx.ProducedOutputAt(idx)
	if err != nil {
		return nil, err
	}
	return &ledger.OutputWithID{
		ID:     tx.OutputID(idx),
		Output: ret,
	}, nil
}

func (tx *Transaction) MustProducedOutputWithIDAt(idx byte) *ledger.OutputWithID {
	ret, err := tx.ProducedOutputWithIDAt(idx)
	util.AssertNoError(err)
	return ret
}

func (tx *Transaction) ProducedOutputs() []*ledger.OutputWithID {
	ret := make([]*ledger.OutputWithID, tx.NumProducedOutputs())
	for i := range ret {
		ret[i] = tx.MustProducedOutputWithIDAt(byte(i))
	}
	return ret
}

func (tx *Transaction) InputAt(idx byte) (ret base.OutputID, err error) {
	if int(idx) >= tx.NumInputs() {
		return [33]byte{}, fmt.Errorf("InputAt: wrong input index")
	}
	ret, err = base.OutputIDFromBytes(tx.MustBytesAtPath(easyfl_util.Concat(ledger.PathToInputIDs, idx)))
	return
}

func (tx *Transaction) MustInputAt(idx byte) base.OutputID {
	ret, err := tx.InputAt(idx)
	util.AssertNoError(err)
	return ret
}

func (tx *Transaction) MustOutputIndexOfTheInput(inputIdx byte) byte {
	return base.MustOutputIndexFromIDBytes(tx.MustBytesAtPath(common.Concat(ledger.PathToInputIDs, inputIdx)))
}

func (tx *Transaction) Inputs() []base.OutputID {
	ret := make([]base.OutputID, tx.NumInputs())
	tx.ForEachInputID(func(i byte, oid base.OutputID) bool {
		ret[i] = oid
		return true
	})
	return ret
}

func (tx *Transaction) MustUnlockDataAt(idx byte) []byte {
	return tx.MustBytesAtPath(easyfl_util.Concat(ledger.PathToUnlockParams, idx))
}

func (tx *Transaction) ConsumedOutputAt(idx byte) (ret ledger.OutputWithID, err error) {
	var oid base.OutputID
	if oid, err = tx.InputAt(idx); err != nil {
		return
	}
	var oData []byte
	if oData, err = tx.BytesAtPath(easyfl_util.Concat(ledger.PathToConsumedOutputs, idx)); err != nil {
		return
	}
	var o *ledger.Output
	if o, err = ledger.OutputFromBytes(oData); err != nil {
		return
	}
	ret = ledger.OutputWithID{
		Output: o,
		ID:     oid,
	}
	return
}

func (tx *Transaction) MustEndorsementAt(idx byte) base.TransactionID {
	data := tx.MustBytesAtPath(easyfl_util.Concat(ledger.PathToEndorsements, idx))
	ret, err := base.TransactionIDFromBytes(data)
	util.AssertNoError(err)
	return ret
}

func (tx *Transaction) UnlockParameters(inputIdx, constraintIdx byte) ([]byte, error) {
	ret, err := tx.BytesAtPath(easyfl_util.Concat(ledger.PathToUnlockParams, inputIdx, constraintIdx))
	if err != nil {
		return nil, err
	}
	return ret, nil
}

func (tx *Transaction) GetLibrary() *ledger.Library {
	return tx.Library
}

func (tx *Transaction) ForEachInputID(fun func(i byte, oid base.OutputID) bool) {
	err := tx.ForEach(func(i byte, data []byte) bool {
		oid, err := base.OutputIDFromBytes(data)
		util.Assertf(err == nil, "ForEachInputID @ %d: %v", i, err)
		return fun(i, oid)
	}, ledger.PathToInputIDs)
	util.AssertNoError(err)
}

func (tx *Transaction) ForEachEndorsement(fun func(idx byte, txid base.TransactionID) bool) {
	err := tx.ForEach(func(i byte, data []byte) bool {
		txid, err := base.TransactionIDFromBytes(data)
		util.Assertf(err == nil, "ForEachEndorsement @ %d: %v", i, err)
		return fun(i, txid)
	}, ledger.PathToEndorsements)
	util.AssertNoError(err)
}

func (tx *Transaction) ForEachProducedOutputData(fun func(idx byte, oData []byte) bool) {
	err := tx.ForEach(func(i byte, data []byte) bool {
		return fun(i, data)
	}, ledger.PathToProducedOutputs)
	util.AssertNoError(err)
}

func (tx *Transaction) ForEachProducedOutput(fun func(idx byte, o *ledger.Output, oid base.OutputID) bool) {
	tx.ForEachProducedOutputData(func(idx byte, oData []byte) bool {
		o, err := ledger.OutputFromBytesWithLib(oData, tx.Library)
		util.AssertNoError(err)
		oid := tx.OutputID(idx)
		if !fun(idx, o, oid) {
			return false
		}
		return true
	})
}

func (tx *Transaction) ForEachConsumedOutput(fun func(idx byte, o ledger.OutputWithID) bool) {
	util.Assertf(!tx.IsPartialContext(), "ForEachConsumedOutput: full context expected")
	n := tx.NumInputs()
	for i := 0; i < n; i++ {
		o, err := tx.ConsumedOutputAt(byte(i))
		util.AssertNoError(err)
		if !fun(byte(i), o) {
			return
		}
	}
}

func (tx *Transaction) OutputID(idx byte) base.OutputID {
	return base.MustNewOutputID(tx.ID(), idx)
}

func (tx *Transaction) InflationAmount() uint64 {
	return uint64(tx.producedAmountTotals[ledger.AmountIndexInflation])
}

func OutputWithIDFromTransactionBytes(txBytes []byte, idx byte) (*ledger.OutputWithID, error) {
	tx, err := Parse(txBytes)
	if err != nil {
		return nil, err
	}
	if int(idx) >= tx.NumProducedOutputs() {
		return nil, fmt.Errorf("wrong output index")
	}
	return tx.ProducedOutputWithIDAt(idx)
}

func OutputsWithIDFromTransactionBytes(txBytes []byte) ([]*ledger.OutputWithID, error) {
	tx, err := Parse(txBytes)
	if err != nil {
		return nil, err
	}

	ret := make([]*ledger.OutputWithID, tx.NumProducedOutputs())
	n := tx.NumProducedOutputs()
	for idx := 0; idx < n; idx++ {
		ret[idx], err = tx.ProducedOutputWithIDAt(byte(idx))
		if err != nil {
			return nil, err
		}
	}
	return ret, nil
}

func (tx *Transaction) InputLoaderByIndex(fetchOutput func(oid base.OutputID) ([]byte, bool)) func(byte) ([]byte, error) {
	return func(idx byte) ([]byte, error) {
		inp := tx.MustInputAt(idx)
		odata, ok := fetchOutput(inp)
		if !ok {
			return nil, fmt.Errorf("can't load input #%d: %s", idx, inp.String())
		}
		return odata, nil
	}
}

func (tx *Transaction) InputLoaderFromState(rdr multistate.StateReader) func(idx byte) ([]byte, error) {
	return tx.InputLoaderByIndex(func(oid base.OutputID) ([]byte, bool) {
		return rdr.GetUTXO(oid)
	})
}

func (tx *Transaction) SequencerAndStemInputData() (seqInputIdx *byte, stemInputIdx *byte, seqID *base.ChainID) {
	if !tx.IsSequencerTransaction() {
		return
	}
	seqMeta := tx.SequencerTransactionData()
	if !seqMeta.SequencerOutputData.ChainConstraint.IsOrigin() {
		seqInputIdx = util.Ref(seqMeta.SequencerOutputData.ChainConstraint.PredecessorInputIndex)
	}
	seqID = util.Ref(seqMeta.SequencerID)

	if tx.IsBranchTransaction() {
		tx.ForEachInputID(func(i byte, oid base.OutputID) bool {
			if oid == seqMeta.StemOutputData.PredecessorOutputID {
				stemInputIdx = util.Ref(i)
			}
			return true
		})
	}
	return
}

// SequencerChainPredecessor returns chain predecessor output ID
// If it is chain origin, it returns nil. Otherwise, it may or may not be a sequencer ID
// It also returns index of the inout
// The predecessor index is not checked by parsing, so an index without an input is an error.
func (tx *Transaction) SequencerChainPredecessor() (base.OutputID, byte, error) {
	seqMeta := tx.SequencerTransactionData()
	util.Assertf(seqMeta != nil, "SequencerChainPredecessor: must be a sequencer transaction")

	if seqMeta.SequencerOutputData.ChainConstraint.IsOrigin() {
		return base.OutputID{}, 0xff, nil
	}
	idx := seqMeta.SequencerOutputData.ChainConstraint.PredecessorInputIndex
	ret, err := tx.InputAt(idx)
	if err != nil {
		return base.OutputID{}, 0, fmt.Errorf("chain predecessor input #%d: %w", idx, err)
	}
	// The following is ensured by the 'chain' and 'sequencer' constraints on the transaction
	// Returned predecessor outputID must be:
	// - if the transaction is branch tx, then it returns tx id which may or may not be a sequencer transaction id
	// - if the transaction is not a branch tx, it must always return sequencer tx id (which may or may not be a branch)
	return ret, idx, nil
}

func (tx *Transaction) FindChainOutput(chainID base.ChainID) *ledger.OutputWithID {
	var ret *ledger.OutputWithID
	tx.ForEachProducedOutput(func(idx byte, o *ledger.Output, oid base.OutputID) bool {
		cc := o.ChainConstraint()
		if cc == nil {
			return true
		}
		cID := cc.ChainID
		if cc.IsOrigin() {
			cID = base.MakeOriginChainID(oid)
		}
		if cID == chainID {
			ret = &ledger.OutputWithID{
				ID:     oid,
				Output: o,
			}
			return false
		}
		return true
	})
	return ret
}

func (tx *Transaction) FindStemProducedOutput() *ledger.OutputWithID {
	if !tx.IsBranchTransaction() {
		return nil
	}
	return tx.MustProducedOutputWithIDAt(tx.SequencerTransactionData().StemOutputIndex)
}

func (tx *Transaction) StateMutations() *multistate.Mutations {
	ret := multistate.NewMutations()
	tx.ForEachInputID(func(i byte, oid base.OutputID) bool {
		ret.InsertDelOutputMutation(oid)
		return true
	})
	tx.ForEachProducedOutput(func(_ byte, o *ledger.Output, oid base.OutputID) bool {
		ret.InsertAddOutputMutation(oid, o)
		return true
	})
	var unspent set256.Set256
	unspent.InsertRange(0, byte(tx.NumProducedOutputs()-1))
	ret.InsertAddTxMutation(tx.ID(), unspent)

	// TODO not correct. ChainIDs of discontinued chains must be deleted. We leave it as is because tx.StateMutations is not used
	//  in the UTXO tangle but mostly in tests
	return ret
}

// BaselineDirection returns the txid to walk from to find this sequencer tx's
// baseline branch. It is not the baseline itself but a direction into the DAG.
//
// Chain ORIGINS are wallet txs, NOT sequencer milestones: a transaction marking an origin as its
// sequencer output gives no direction. For every sequencer milestone (chain transition), the easyfl `_sequencer`
// rule (see def/sequencer.easyfl) guarantees a usable baseline source:
//   - explicit baseline if set;
//   - same-slot sequencer predecessor (its txid);
//   - branch tx: the chain predecessor (cross-slot);
//   - otherwise: at least one endorsement (endorsement[0]).
//
// It is called before full validation, so these guarantees do not hold yet: a transaction without
// a direction is an error, and the attacher rejects it as invalid.
func (tx *Transaction) BaselineDirection() (ret base.TransactionID, err error) {
	util.Assertf(tx.IsSequencerTransaction(), "tx.IsSequencerTransaction()")
	var ok bool
	if ret, ok = tx.ExplicitBaseline(); ok {
		return
	}
	predOid, idx, err := tx.SequencerChainPredecessor()
	if err != nil {
		return base.TransactionID{}, fmt.Errorf("BaselineDirection: %w", err)
	}
	if idx == 0xff {
		return base.TransactionID{}, fmt.Errorf("BaselineDirection: the sequencer output is a chain origin; origins are wallet transactions")
	}
	if predOid == (base.OutputID{}) {
		// an input ID of all zeros parses, and a branch would take it as its direction
		return base.TransactionID{}, fmt.Errorf("BaselineDirection: the chain predecessor is the zero output ID")
	}
	if predOid.Slot() == tx.Slot() && predOid.IsSequencerTransaction() {
		// predecessor is a sequencer milestone in the same slot
		ret = predOid.TransactionID()
		return
	}
	// the predecessor is cross-slot, or it is not a sequencer transaction.
	if tx.IsBranchTransaction() {
		// for branch transactions, the baseline direction is the predecessor
		ret = predOid.TransactionID()
		return
	}
	// the _sequencer cross-slot rule requires an endorsement here (explicit-baseline was handled above)
	if tx.NumEndorsements() == 0 {
		return base.TransactionID{}, fmt.Errorf("BaselineDirection: cross-slot chain predecessor without an endorsement or explicit baseline")
	}
	ret = tx.MustEndorsementAt(0)
	return
}

func (tx *Transaction) TotalProducedAmounts() []int64 {
	return tx.producedAmountTotals
}

func (tx *Transaction) InputCommitment() []byte {
	return tx.MustBytesAtPath(ledger.PathToInputCommitment)
}

// DepositExemptOutputCost is the attachment cost of a produced output that pays no storage deposit
// (tag-along, sendWithDeadline); any other input or output costs 1. Such an output can stay in the
// state for nothing, so its price is paid in the milestone's attachment budget instead: it bounds how
// many of them one milestone can bring into the state. It applies to sequencer transactions too.
const DepositExemptOutputCost = 10

// CostsAsDepositExempt reports whether an output with this lock costs DepositExemptOutputCost. The stem
// is exempt from the deposit too but is not charged: every branch carries exactly one.
func CostsAsDepositExempt(lock ledger.Lock) bool {
	switch lock.(type) {
	case *ledger.TagAlongLock, *ledger.SendWithDeadlineLock:
		return true
	}
	return false
}

// DepositExemptOutputCostFromSlot is the first slot whose transactions are charged
// DepositExemptOutputCost. The attachment budget decides whether a milestone is valid, so every node
// must switch at the same slot.
var DepositExemptOutputCostFromSlot uint32 = 372000

// AttachmentCost is what the transaction adds to the attachment budget of a milestone whose past cone
// brings it into the state. Requires the partial context to have been validated.
func (tx *Transaction) AttachmentCost() int {
	util.Assertf(tx.partialContextValidated, "AttachmentCost: partial context not validated")
	ret := tx.NumInputs() + tx.NumProducedOutputs()
	if tx.Slot() >= DepositExemptOutputCostFromSlot {
		ret += (DepositExemptOutputCost - 1) * tx.numDepositExemptOutputs
	}
	return ret
}

// ConsumedOutputHash is ias blake2b hash of the tuple composed of output data
func (tx *Transaction) ConsumedOutputHash() [32]byte {
	util.Assertf(!tx.IsPartialContext(), "ConsumedOutputHash: can't be ekeleton context")
	return blake2b.Sum256(tx.MustBytesAtPath(ledger.PathToConsumedOutputs))
}

// tree returns the current tuple tree (partial or full context). The pointer is published
// atomically by SetFullContext, so concurrent readers always observe a fully-built tree.
func (tx *Transaction) tree() *tuples.Tree {
	return tx.treePtr.Load()
}

// The following delegate to the (atomically published) tuple tree. They used to be promoted
// from an embedded *tuples.Tree; that embedding was removed so the partial->full promotion can
// republish the tree without racing concurrent readers.
func (tx *Transaction) BytesAtPath(path []byte) ([]byte, error) { return tx.tree().BytesAtPath(path) }
func (tx *Transaction) MustBytesAtPath(path []byte) []byte      { return tx.tree().MustBytesAtPath(path) }
func (tx *Transaction) NumElementsAtPath(path []byte) (int, error) {
	return tx.tree().NumElementsAtPath(path)
}
func (tx *Transaction) MustNumElementsAtPath(path []byte) int {
	return tx.tree().MustNumElementsAtPath(path)
}
func (tx *Transaction) Subtree(path []byte) (*tuples.Tree, error) { return tx.tree().Subtree(path) }
func (tx *Transaction) ForEach(fun func(i byte, data []byte) bool, path []byte) error {
	return tx.tree().ForEach(fun, path)
}
func (tx *Transaction) ForEachIndex(fun func(i byte) bool, path []byte) error {
	return tx.tree().ForEachIndex(fun, path)
}
func (tx *Transaction) ForEachReverse(fun func(i byte, data []byte) bool, path []byte) error {
	return tx.tree().ForEachReverse(fun, path)
}

func (tx *Transaction) ConsumedOutput(idx byte) (*ledger.Output, error) {
	ret, err := tx.ConsumedOutputAt(idx)
	if err != nil {
		return nil, err
	}
	return ret.Output, nil
}

func (tx *Transaction) ConsumedTotal(i byte) (ret int64) {
	if i == 0 {
		return tx.totalConsumedTokenBalance
	}
	tx.ForEachConsumedOutput(func(idx byte, o ledger.OutputWithID) bool {
		ret += o.Amounts().VectorElement(i)
		return true
	})
	return
}

func (tx *Transaction) ProducedTotal(i byte) int64 {
	util.Assertf(int(i) < len(tx.producedAmountTotals), "ProducedTotal: wrong index %d", i)
	return tx.producedAmountTotals[i]
}

func (tx *Transaction) HolderID() (base.HolderID, error) {
	sig, err := tx.Signature()
	if err != nil {
		return [32]byte{}, err
	}
	return sig.HolderID(), nil
}

// HasOutputForSequencer returns true if any produced output has a lock targeting
// the given sequencer chain ID (chainLock, tagAlong, or delegateLock).
func (tx *Transaction) HasOutputForSequencer(seqID base.ChainID) bool {
	found := false
	tx.ForEachProducedOutput(func(_ byte, o *ledger.Output, _ base.OutputID) bool {
		lock := o.Lock()
		switch l := lock.(type) {
		case ledger.ChainLock:
			if l.ChainID() == seqID {
				found = true
				return false
			}
		case *ledger.TagAlongLock:
			if l.TargetSequencerID == seqID {
				found = true
				return false
			}
		case *ledger.DelegateLock:
			if l.Target == seqID {
				found = true
				return false
			}
		}
		return true
	})
	return found
}
