package api

import (
	"sync"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
)

// UptimeCounter counts the uptime of the delegation rating (kb/library_upgrade9.md): for each
// sequencer, the number of the last txbuildercore.UptimeWindowSlots slots in which it had an
// ordinary milestone in the agreed history. Slot t counts when the state of a branch on the
// latest reliable branch's lineage holds the sequencer's output produced by a milestone of slot t
// that is not a branch. One point lookup per branch and sequencer, kept per branch, so a new
// latest reliable branch costs the lookups of one branch.
type UptimeCounter struct {
	mutex sync.Mutex
	// slot of the milestone whose output the branch's state holds per sequencer, 0 for none or a branch
	perBranch map[base.TransactionID]map[base.ChainID]uint32
}

func NewUptimeCounter() *UptimeCounter {
	return &UptimeCounter{perBranch: make(map[base.TransactionID]map[base.ChainID]uint32)}
}

// Count returns the uptime of each of seqIDs over the lineage of lrb; a nil counter counts nothing.
func (u *UptimeCounter) Count(store global.StoreReader, lrb *multistate.BranchData, seqIDs []base.ChainID) map[base.ChainID]uint32 {
	if u == nil {
		return nil
	}
	u.mutex.Lock()
	defer u.mutex.Unlock()

	// the window is the slots lrbSlot-360 to lrbSlot-1, whose milestones the branches from slot
	// lrbSlot-359 on hold
	lrbSlot := lrb.Stem.ID.Slot()
	const window = txbuildercore.UptimeWindowSlots
	inWindow := func(slot uint32) bool { return slot+window >= lrbSlot && slot < lrbSlot }
	active := make(map[base.ChainID]map[uint32]struct{}, len(seqIDs))
	for _, id := range seqIDs {
		active[id] = make(map[uint32]struct{})
	}
	visited := make(map[base.TransactionID]struct{})
	multistate.IterateBranchChainBack(store, lrb, func(branchID *base.TransactionID, branch *multistate.BranchData) bool {
		if branchID.Slot()+window <= lrbSlot {
			return false
		}
		visited[*branchID] = struct{}{}
		slots := u.perBranch[*branchID]
		if slots == nil {
			slots = make(map[base.ChainID]uint32)
			u.perBranch[*branchID] = slots
		}
		var rdr multistate.SugaredStateReader
		for _, id := range seqIDs {
			slot, known := slots[id]
			if !known {
				if rdr.IndexedStateReader == nil {
					rdr = multistate.MustNewSugaredReadableState(store, branch.Root)
				}
				if o, err := rdr.GetChainOutputWithID(id); err == nil && !o.ID.IsBranchTransaction() {
					slot = o.ID.Slot()
				}
				slots[id] = slot
			}
			if slot > 0 && inWindow(slot) {
				active[id][slot] = struct{}{}
			}
		}
		return true
	})
	// keep only the branches of the current window
	for id := range u.perBranch {
		if _, ok := visited[id]; !ok {
			delete(u.perBranch, id)
		}
	}
	ret := make(map[base.ChainID]uint32, len(seqIDs))
	for id, slots := range active {
		ret[id] = uint32(len(slots))
	}
	return ret
}
