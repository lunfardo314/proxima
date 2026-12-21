package peering

import (
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

// The pace of incoming frames is one per peer and protocol: the streams a peer opens share it, so
// opening more of them brings no more frames. Another peer has its own.
func TestStreamLimiterSharedByPeer(t *testing.T) {
	ps := &Peers{peers: map[peer.ID]*Peer{"a": {}, "b": {}}}
	gossip := func(p *Peer) **rate.Limiter { return &p.gossipLimiter }
	pull := func(p *Peer) **rate.Limiter { return &p.pullLimiter }

	first := ps.streamLimiter("a", gossip, 10, 10)
	require.Same(t, first, ps.streamLimiter("a", gossip, 10, 10))
	require.NotSame(t, first, ps.streamLimiter("a", pull, 10, 10))
	require.NotSame(t, first, ps.streamLimiter("b", gossip, 10, 10))
	require.NotNil(t, ps.streamLimiter("unregistered", gossip, 10, 10))
}
