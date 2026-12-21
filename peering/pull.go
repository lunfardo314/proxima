package peering

import (
	"bytes"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/lunfardo314/proxima/ledger/base"
	"golang.org/x/time/rate"
)

// pull request message 1st byte is the type of the message. The rest is message body

const PullTransactions = byte(iota)

// Per-stream pull-request pace. Each frame triggers a BadgerDB read and a reply
// of up to the max payload for a 33-byte request, so an unpaced peer streaming
// pulls is a CPU/IO/bandwidth amplifier. The limiter throttles rather than drops,
// so a genuinely catching-up peer still gets served, just paced. Scoped to the
// stream, so one greedy peer cannot slow service to others.
const (
	pullRequestsPerSecond = 500
	pullRequestsBurst     = 500
)

func (ps *Peers) pullStreamHandler(stream network.Stream) {
	defer func() {
		_ = stream.Close()
	}()

	if ps.cfg.IgnoreAllPullRequests {
		// ignore all pull requests
		return
	}

	id := stream.Conn().RemotePeer()

	if !ps.admitStream(id) {
		_ = stream.Reset()
		return
	}
	_, static := ps.knownPeer(id, nil)
	if !static && ps.cfg.AcceptPullRequestsFromStaticPeersOnly {
		// ignore pull requests from automatic peers
		return
	}

	// receive start
	_, err := readFrame(stream)
	if err != nil {
		return
	}
	var msgData []byte

	// per-peer pace: throttle the reader so a peer cannot outpace the DB reads
	// and replies its pulls trigger. Blocking here applies backpressure to the
	// wire (QUIC flow control) rather than dropping requests.
	limiter := ps.streamLimiter(id, func(p *Peer) **rate.Limiter { return &p.pullLimiter }, pullRequestsPerSecond, pullRequestsBurst)

	for {
		if err = limiter.Wait(ps.Ctx()); err != nil {
			return
		}
		msgData, err = readFrame(stream)
		ps.knownPeer(id, func(p *Peer) {
			p.numIncomingPull++
			if err == nil {
				p.lastMsgTime = time.Now()
			}
		})

		ps.inMsgCounter.Inc()
		switch {
		case err != nil:
			return
		case len(msgData) == 0:
			ps.Log().Errorf("pull: error while reading message from peer %s: empty data", id.String())
			return
		case msgData[0] != PullTransactions:
			if err = ps.handleLineageMsg(id, msgData); err != nil {
				ps.Log().Errorf("pull: %v", err)
				return
			}
			continue
		}

		var txid base.TransactionID
		txid, err = decodePullTransactionMsg(msgData)
		if err != nil {
			ps.Log().Errorf("pull: error while decoding message: %v", err)
			return
		}

		ps.evidenceMessage()

		go ps.onReceivePullTx(id, txid)
		ps.pullRequestsIn.Inc()
	}
}

func (ps *Peers) sendPullTransactionToPeers(ids []peer.ID, txid base.TransactionID) {
	msg := _pullTransaction{
		txid: txid,
	}
	ps.sendMsgBytesOutMulti(ids, ps.lppProtocolPull, msg.Bytes())
	// a pull is broadcast to all alive peers; count one sent message per target, mirroring
	// pullRequestsIn which counts one per received frame
	ps.pullRequestsOut.Add(float64(len(ids)))
}

// PullTransactionsFromPeers sends pull request to all peers that respond to pull requests
func (ps *Peers) PullTransactionsFromPeers(txid base.TransactionID) int {
	targets := ps.allAliveIDs()
	ps.sendPullTransactionToPeers(targets, txid)
	return len(targets)
}

func encodePullTransactionMsg(txid base.TransactionID) []byte {
	var buf bytes.Buffer
	// write request type byte
	buf.WriteByte(PullTransactions)
	buf.Write(txid[:])
	return buf.Bytes()
}

func decodePullTransactionMsg(data []byte) (base.TransactionID, error) {
	if len(data) != 1+base.TransactionIDLength || data[0] != PullTransactions {
		return base.TransactionID{}, fmt.Errorf("not a pull txransactions message")
	}
	return base.TransactionIDFromBytes(data[1:])
}

// out message wrappers
type _pullTransaction struct {
	txid base.TransactionID
}

func (pt *_pullTransaction) Bytes() []byte { return encodePullTransactionMsg(pt.txid) }

func (ps *Peers) allAliveIDs() []peer.ID {
	ret := make([]peer.ID, 0)

	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	for _, p := range ps.peers {
		if ps._isAlive(p) {
			ret = append(ret, p.id)
		}
	}
	return ret
}
