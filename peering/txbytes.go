package peering

import (
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/unitrie/common"
	"golang.org/x/time/rate"
)

// Per-stream gossip ingest pace. Each frame spawns a goroutine and pushes onto
// the unbounded input queue, which never blocks — so without this a peer can
// outrun the single consumer and grow the queue without bound (memory DoS). The
// limiter blocks the reader, applying backpressure to the wire (QUIC flow
// control) rather than dropping: no transaction is lost. The ceiling is far above
// any legitimate live per-peer propagation rate, so it bites only a deliberate
// flood, not honest traffic.
const (
	gossipFramesPerSecond = 2000
	gossipFramesBurst     = 2000
)

func (ps *Peers) gossipStreamHandler(stream network.Stream) {
	defer func() {
		_ = stream.Close()
	}()

	id := stream.Conn().RemotePeer()

	if !ps.admitStream(id) {
		// Reset, not just close: the sender learns at once that the stream is refused.
		_ = stream.Reset()
		return
	}

	// receive start
	_, err := readFrame(stream)
	if err != nil {
		return
	}

	// Wire format (post metadata-refactor §7): [txid(32)] [txBytes].
	// The 1-byte length-prefixed metadata block has been removed; persistent
	// transaction metadata is gone (deterministic aggregates live on the stem).
	var msg, txBytes []byte
	var txIDPrefix base.TransactionID

	// per-peer pace: backpressure a peer that outruns the single input-queue
	// consumer, so the unbounded queue cannot grow without bound under a flood.
	limiter := ps.streamLimiter(id, func(p *Peer) **rate.Limiter { return &p.gossipLimiter }, gossipFramesPerSecond, gossipFramesBurst)

	for {
		if err = limiter.Wait(ps.Ctx()); err != nil {
			return
		}
		msg, err = readFrame(stream)
		ps.inMsgCounter.Inc()
		ps.knownPeer(id, func(p *Peer) {
			p.numIncomingTx++
			if err == nil {
				p.lastMsgTime = time.Now()
			}
		})
		if err != nil {
			return
		}
		if len(msg) < base.TransactionIDLength {
			// protocol violation
			err = fmt.Errorf("gossip: wrong tx message from peer %s (txid prefix): at least 32 bytes expected", id.String())
			ps.Log().Error(err)
			ps.dropPeer(id, err.Error())
			return
		}
		txIDPrefix, err = base.TransactionIDFromBytes(msg[:base.TransactionIDLength])
		if err != nil {
			// protocol violation
			err = fmt.Errorf("gossip: wrong tx message from peer (txid prefix) %s: %v", id.String(), err)
			ps.Log().Error(err)
			ps.dropPeer(id, err.Error())
			return
		}
		txBytes = msg[base.TransactionIDLength:]

		ps.evidenceMessage()

		ps.transactionsReceivedCounter.Inc()
		ps.txBytesReceivedCounter.Add(float64(len(msg)))

		go ps.onReceiveTx(id, txBytes, txIDPrefix)
	}
}

// Wire format (post metadata-refactor §7): [txid(32)] [txBytes].
func gossipMsg(txid base.TransactionID, txBytes []byte) []byte {
	return common.Concat(txid[:], txBytes)
}

func (ps *Peers) GossipTxBytesToPeers(txBytes []byte, txid base.TransactionID, except ...peer.ID) {
	if ps.dummyGossip != nil {
		ps.dummyGossip(txBytes, txid)
		return
	}
	targets := ps.gossipTargets(except...)
	ps.sendMsgBytesOutMulti(targets, ps.lppProtocolGossip, gossipMsg(txid, txBytes))
}

func (ps *Peers) SendTxBytesToPeer(id peer.ID, txBytes []byte, txid base.TransactionID) bool {
	return ps.sendMsgBytesOut(id, ps.lppProtocolGossip, gossipMsg(txid, txBytes))
}
