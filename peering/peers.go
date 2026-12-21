package peering

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	p2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/discovery/routing"
	p2putil "github.com/libp2p/go-libp2p/p2p/discovery/util"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	"github.com/libp2p/go-libp2p/p2p/protocol/ping"
	p2pquic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	reuse "github.com/libp2p/go-libp2p/p2p/transport/quicreuse"
	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util/set"
	"github.com/multiformats/go-multiaddr"
	"github.com/multiformats/go-multistream"
	"golang.org/x/exp/maps"
	"golang.org/x/time/rate"
)

func NewPeersDummy() *Peers {
	ret := &Peers{
		peers:           make(map[peer.ID]*Peer),
		reconnecting:    set.New[peer.ID](),
		pendingDialing:  set.New[peer.ID](),
		otherLedger:     make(map[peer.ID]time.Time),
		churnCooldown:   make(map[peer.ID]time.Time),
		connMap:         make(map[string]connEntry),
		onReceiveTx:     func(_ peer.ID, _ []byte, _ base.TransactionID) {},
		onReceivePullTx: func(_ peer.ID, _ base.TransactionID) {},
	}
	//ret.registerMetrics()
	return ret
}

// NewPeersDummyGossiping is a dummy which hands every gossiped transaction to fun
func NewPeersDummyGossiping(fun func(txBytes []byte, txid base.TransactionID)) *Peers {
	ret := NewPeersDummy()
	ret.dummyGossip = fun
	return ret
}

func New(env environment, cfg *Config) (*Peers, error) {
	hostIDPrivateKey, err := p2pcrypto.UnmarshalEd25519PrivateKey(cfg.HostIDPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("wrong private key: %w", err)
	}

	// Watermarks count TOTAL libp2p connections (statics + dynamics). Static
	// peers are Protect-ed (see addStaticPeer) so trims target only dynamics;
	// shifting the watermarks by numStatic ensures the cap on dynamics is
	// exactly cfg.MaxDynamicPeers after a trim down to lo.
	numStatic := len(cfg.PreConfiguredPeers)
	connManager, err := connmgr.NewConnManager(
		numStatic+cfg.MaxDynamicPeers,   // lo,
		numStatic+cfg.MaxDynamicPeers+5, // hi,
	)
	if err != nil {
		return nil, fmt.Errorf("unable to create ConnManager: %w", err)
	}

	options := []libp2p.Option{
		libp2p.Identity(hostIDPrivateKey),
		libp2p.ListenAddrStrings(fmt.Sprintf("/ip4/0.0.0.0/udp/%d/quic-v1", cfg.HostPort)),
		libp2p.Transport(p2pquic.NewTransport),
		libp2p.NoSecurity,
		libp2p.DisableRelay(),
		libp2p.AddrsFactory(FilterAddresses(cfg.AllowLocalIPs, cfg.HostPort, cfg.HostExternalIPs)),
		libp2p.ConnectionManager(connManager),
	}

	if !cfg.DisableQuicreuse {
		options = append(options, libp2p.QUICReuse(reuse.NewConnManager))
	}

	lppHost, err := libp2p.New(options...)

	if err != nil {
		return nil, fmt.Errorf("unable create libp2p host: %w", err)
	}

	// Fixed rendezvous: always use genesis (slot 0) library hash.
	// Network isolation for upgrades is handled by TxVersion validation
	// in transaction parsing, not by peering separation.
	ledgerLibraryHash := ledger.L(0).LibraryHash()
	rendezvousNumber := binary.BigEndian.Uint64(ledgerLibraryHash[:8])

	dagStores, err := resolveNamedPeers(cfg, cfg.DAGStores, "dagstores")
	if err != nil {
		return nil, err
	}
	feeders, err := resolveNamedPeers(cfg, cfg.Feeders, "feeders")
	if err != nil {
		return nil, err
	}

	stoppedCtx, stop := context.WithCancel(env.Ctx())
	ret := &Peers{
		environment:             env,
		cfg:                     cfg,
		host:                    lppHost,
		stoppedCtx:              stoppedCtx,
		stop:                    stop,
		peers:                   make(map[peer.ID]*Peer),
		staticPeers:             make(map[peer.ID]multiaddr.Multiaddr),
		reconnecting:            set.New[peer.ID](),
		pendingDialing:          set.New[peer.ID](),
		otherLedger:             make(map[peer.ID]time.Time),
		churnCooldown:           make(map[peer.ID]time.Time),
		onReceiveTx:             func(_ peer.ID, _ []byte, _ base.TransactionID) {},
		onReceivePullTx:         func(_ peer.ID, _ base.TransactionID) {},
		lppProtocolGossip:       protocol.ID(fmt.Sprintf(lppProtocolGossip, rendezvousNumber)),
		lppProtocolPull:         protocol.ID(fmt.Sprintf(lppProtocolPull, rendezvousNumber)),
		lppProtocolConnectivity: protocol.ID(fmt.Sprintf(lppProtocolConnectivity, rendezvousNumber)),
		lppProtocolDAGStore:     protocol.ID(fmt.Sprintf(lppProtocolDAGStore, rendezvousNumber)),
		dagStores:               dagStores,
		feeders:                 feeders,
		rendezvousString:        fmt.Sprintf("%d", rendezvousNumber),
		connMap:                 make(map[string]connEntry),
	}

	// register the Notifiee for connection-level events. CONNECTED/LOST CONNECTION
	// log lines and static-peer reconnect scheduling are driven from here.
	ret.host.Network().Notify(&peeringNotifiee{ps: ret})

	// register the libp2p ping protocol on the host (so we both respond to
	// peers' pings and can measure outgoing RTT to them).
	ret.pingService = ping.NewPingService(ret.host)

	// Handlers go up before any peer can connect: a peer whose stream meets
	// "protocol not supported" bans this node for 10 minutes as being on another ledger.
	ret.host.SetStreamHandler(ret.lppProtocolGossip, ret.gossipStreamHandler)
	ret.host.SetStreamHandler(ret.lppProtocolPull, ret.pullStreamHandler)
	if !cfg.ConnectivityDisabled {
		ret.host.SetStreamHandler(ret.lppProtocolConnectivity, ret.connectivityStreamHandler)
	}
	ret.host.SetStreamHandler(ret.lppProtocolDAGStore, ret.dagStoreStreamHandler)

	env.Log().Infof("[peering] rendezvous number is %d", rendezvousNumber)
	for name, maddr := range cfg.PreConfiguredPeers {
		if err = ret.addStaticPeer(maddr.Multiaddr, name); err != nil {
			return nil, err
		}
	}
	env.Log().Infof("[peering] number of statically pre-configured peers (manual peering): %d", len(cfg.PreConfiguredPeers))

	if ret.isAutopeeringEnabled() {
		// autopeering enabled. The node also acts as a bootstrap node
		bootstrapPeers := peerstore.AddrInfos(ret.host.Peerstore(), maps.Keys(ret.peers))
		ret.kademliaDHT, err = dht.New(env.Ctx(), lppHost,
			dht.Mode(dht.ModeAutoServer),
			dht.RoutingTableRefreshPeriod(5*time.Second),
			dht.BootstrapPeers(bootstrapPeers...),
		)
		if err != nil {
			return nil, err
		}

		if err = ret.kademliaDHT.Bootstrap(env.Ctx()); err != nil {
			return nil, err
		}
		ret.routingDiscovery = routing.NewRoutingDiscovery(ret.kademliaDHT)
		p2putil.Advertise(env.Ctx(), ret.routingDiscovery, ret.rendezvousString)

		env.Log().Infof("[peering] autopeering is enabled with max dynamic peers = %d", cfg.MaxDynamicPeers)

	} else {
		env.Log().Infof("[peering] autopeering is disabled")
	}
	env.Log().Infof("[peering] ignore all pull requests: %v", cfg.IgnoreAllPullRequests)
	env.Log().Infof("[peering] only pull requests from static peers are accepted: %v", cfg.AcceptPullRequestsFromStaticPeersOnly)
	env.Log().Infof("[peering] connectivity-mapping protocol enabled: %v", !cfg.ConnectivityDisabled)

	ret.registerMetrics()

	// "Disconnected from the network" means no incoming gossip, pull or connectivity
	// traffic for at least one slot — at steady state every node should see ≥1 inbound
	// message per slot, so silence longer than that means the node is effectively
	// isolated. Pure inbound-traffic signal, independent of per-peer connection state:
	// a node connected to peers which do not send to it (they never registered it, or
	// run a version that does not register inbound peers) is silent too, and cannot
	// sync, so the warning names the connected peers and repeats while it lasts.
	disconnLogThreshold := ledger.SlotDuration()
	const disconnRepeatTicks = 6
	disconnectedTicks := 0
	ret.RepeatInBackground("disconn_log_loop", disconnLogThreshold, func() bool {
		d := ret.DurationSinceLastMessageFromPeer()
		switch {
		case d > disconnLogThreshold:
			if disconnectedTicks%disconnRepeatTicks == 0 {
				aliveStatic, aliveDynamic := ret.NumAlive()
				if aliveStatic+aliveDynamic == 0 {
					ret.Log().Warnf("[peering] node is DISCONNECTED from the network (no incoming message for %v, no connected peers)", d)
				} else {
					ret.Log().Warnf("[peering] node is DISCONNECTED from the network: no incoming message for %v although connected to %d peer(s). "+
						"The peers do not send to this node — they have not registered it as their peer (e.g. their dynamic peer slots are all taken). "+
						"Without incoming branches the node cannot sync",
						d, aliveStatic+aliveDynamic)
				}
			}
			disconnectedTicks++
		case disconnectedTicks > 0:
			ret.Log().Infof("[peering] node RECONNECTED to the network")
			disconnectedTicks = 0
		}
		return true
	})

	env.Log().Infof("[peering] initialized successfully")

	return ret, nil
}

func NewPeersFromConfig(env environment) (*Peers, error) {
	cfg, err := ReadConfig()
	if err != nil {
		return nil, err
	}

	return New(env, cfg)
}

func (ps *Peers) SelfPeerID() peer.ID {
	return ps.host.ID()
}

func (ps *Peers) Host() host.Host {
	return ps.host
}

func (ps *Peers) Run() {
	ps.environment.MarkWorkProcessStarted(Name)
	// silence is measured from start: a node which never received anything must warn too
	ps.evidenceMessage()

	// lppConnectivity network-mapping overlay. When disabled the handler is not
	// registered and the emit loop does not run, so the protocol is simply absent
	// (incoming streams get "protocol not supported"). See connectivity.go.
	if !ps.cfg.ConnectivityDisabled {
		ps.RepeatInBackground("connectivity_emit_loop", connectivityEmitInterval, func() bool {
			ps.emitConnectivity()
			return true
		})
		ps.RepeatInBackground("connectivity_evict_loop", connectivityEntryTTL, func() bool {
			ps.evictStaleConnEntries()
			return true
		})
	}

	ps.RepeatInBackground("peering_log_peers_loop", logPeersEvery, func() bool {
		aliveStatic, aliveDynamic := ps.NumAlive()

		ps.Log().Infof("[peering] node is connected to %d peer(s). Static: %d/%d, dynamic %d/%d",
			aliveStatic+aliveDynamic, aliveStatic, len(ps.cfg.PreConfiguredPeers),
			aliveDynamic, ps.cfg.MaxDynamicPeers)
		return true
	}, true)

	if ps.isAutopeeringEnabled() {
		ps.RepeatInBackground("autopeering_loop", checkPeersEvery, func() bool {
			ps.dropIdlePeers()
			ps.discoverPeersIfNeeded()
			return true
		}, true)
	}

	ps.RepeatInBackground(Name+"_update_peer_metrics", 2*time.Second, func() bool {
		ps.updatePeerMetrics(ps.peerStats())
		return true
	})

	ps.RepeatInBackground("peer_rtt_loop", peerRTTInterval, func() bool {
		ps.measurePeerRTTs()
		return true
	})

	ps.Log().Infof("[peering] libp2p host %s (self) started on %v with %d pre-configured peers, maximum dynamic peers: %d, autopeering enabled: %v",
		ShortPeerIDString(ps.host.ID()), ps.host.Addrs(), len(ps.cfg.PreConfiguredPeers), ps.cfg.MaxDynamicPeers, ps.isAutopeeringEnabled())
	_ = ps.Log().Sync()
}

func (ps *Peers) isAutopeeringEnabled() bool {
	return ps.cfg.MaxDynamicPeers > 0
}

func (ps *Peers) Stop() {
	ps.stopOnce.Do(func() {
		ps.environment.MarkWorkProcessStopped(Name)

		ps.Log().Infof("[peering] stopping libp2p host %s (self)..", ShortPeerIDString(ps.host.ID()))
		_ = ps.Log().Sync()
		// cancel the per-Peers context first so background goroutines (e.g.
		// scheduleStaticReconnect) bail out before we tear down libp2p.
		if ps.stop != nil {
			ps.stop()
		}
		if ps.kademliaDHT != nil {
			_ = ps.kademliaDHT.Close()
		}
		_ = ps.host.Close()
		ps.Log().Infof("[peering] libp2p host %s (self) has been stopped", ShortPeerIDString(ps.host.ID()))
	})
}

// _findMultiaddr has been introduced because libp2p multiaddr.Multiaddr is no longer comparable ans slices.Index cannot be used
func _findMultiaddr(lst []multiaddr.Multiaddr, maddr multiaddr.Multiaddr) int {
	for i := range lst {
		if maddr.Equal(lst[i]) {
			return i
		}
	}
	return -1
}

// addStaticPeer adds preconfigured peer to the list. It will never be deleted
func (ps *Peers) addStaticPeer(maddr multiaddr.Multiaddr, name string) error {
	if _findMultiaddr(ps.host.Addrs(), maddr) > 0 {
		ps.Log().Warnf("[peering] ignore static peer with the multiaddress of the host")
		return nil
	}

	info, err := peer.AddrInfoFromP2pAddr(maddr)
	if err != nil {
		return fmt.Errorf("can't get multiaddress info: %v", err)
	}
	ps.Log().Infof("[peering] added pre-configured peer %s as '%s'", maddr.String(), name)
	ps.addPeer(info, name, true)
	// tell ConnManager not to trim this connection when it hits the high watermark.
	ps.host.ConnManager().Protect(info.ID, "static")
	if _, found := ps.staticPeers[info.ID]; !found {
		ps.staticPeers[info.ID] = maddr
	}
	return nil
}

func (ps *Peers) addPeer(addrInfo *peer.AddrInfo, name string, static bool) (success bool) {
	if addrInfo.ID == ps.host.ID() {
		return false
	}
	ps.withPeer(addrInfo.ID, func(p *Peer) {
		if p != nil || ps.pendingDialing.Contains(addrInfo.ID) {
			return
		}
		// The cap is checked and the slot reserved under the same lock, so a
		// discovery tick cannot launch more dials than the cap while earlier
		// dials are still connecting.
		if !static && ps.numDynamicOrPendingLocked() >= ps.cfg.MaxDynamicPeers {
			return
		}
		ps._addPeer(addrInfo, name, static)
		success = true
	})
	return
}

func (ps *Peers) NewStream(peerID peer.ID, pID protocol.ID, timeout time.Duration) (network.Stream, error) {
	ctx, cancel := context.WithTimeout(ps.Ctx(), timeout)
	defer cancel()
	stream, err := ps.host.NewStream(ctx, peerID, pID)
	if err == nil {
		// force the start of the streamHandler on the peer to avoid the stream reset error
		err = writeFrame(stream, []byte("Start"))
		if err != nil {
			_ = stream.Close()
			return nil, err
		}
	}

	return stream, err
}

// dialPeer establishes the libp2p connection to the peer and initialises the
// peerStream map with an empty entry per application protocol. The actual
// protocol streams are opened lazily on first send via ensurePeerStream — the
// same redial path that handles transient stream resets. This avoids paying
// 3x multistream-select negotiation up front (one RTT per stream per new
// peer) when only one protocol is likely to be used first, and unifies
// "initial open" with "reopen after reset" in a single code path.
//
// peerstore addresses are registered by _addPeer before this goroutine runs,
// so passing AddrInfo with ID only is sufficient — libp2p resolves the addrs
// from the peerstore.
func (ps *Peers) dialPeer(peerID peer.ID, p *Peer) error {
	timeout := 15 * time.Second
	ctx, cancel := context.WithTimeout(ps.Ctx(), timeout)
	defer cancel()

	if err := ps.host.Connect(ctx, peer.AddrInfo{ID: peerID}); err != nil {
		return err
	}
	p.streams = ps.newPeerStreams(peerID)
	return nil
}

func (ps *Peers) _addPeer(addrInfo *peer.AddrInfo, name string, static bool) {
	for _, a := range addrInfo.Addrs {
		ps.host.Peerstore().AddAddr(addrInfo.ID, a, peerstore.PermanentAddrTTL)
	}

	if static {
		// Track static peers immediately so scheduleStaticReconnect (which checks
		// ps.peers[id]) can drive the dial loop with backoff. Initialize the
		// per-protocol stream map up front — sendMsgBytesOut requires
		// p.streams[protocolID] to exist (the cached stream itself is opened
		// lazily by ensurePeerStream on first send). scheduleStaticReconnect's
		// host.Connect establishes the underlying libp2p connection; the first
		// gossip / pull then opens the actual stream over it.
		p := &Peer{
			id:        addrInfo.ID,
			name:      name,
			isStatic:  true,
			whenAdded: time.Now(),
			streams:   ps.newPeerStreams(addrInfo.ID),
		}
		ps.peers[addrInfo.ID] = p
		go ps.scheduleStaticReconnect(addrInfo.ID)
		return
	}

	// Dynamic peer: the slot is reserved now and released when the dial finishes
	// (success or failure). libp2p's Connect dedups in-flight dials internally;
	// autopeering may rediscover and retry on a future tick if the dial fails.
	ps.pendingDialing.Insert(addrInfo.ID)
	go ps.dialDynamicPeer(addrInfo.ID, name)
}

// dialDynamicPeer performs the outbound dial for an autopeering candidate whose
// slot was reserved by addPeer. The "added dynamic peer" log is emitted HERE, on
// dial success — not at discovery — so an unreachable candidate (filtered/down
// p2p port) that never enters ps.peers is silently retried instead of re-logged
// on every tick.
func (ps *Peers) dialDynamicPeer(id peer.ID, name string) {
	time.Sleep(100 * time.Millisecond)

	// A candidate found through the DHT is often connected already, over a
	// connection the DHT keeps. Dialling would then reuse it, and a node on an older
	// release, which admits a peer only when a new connection arrives, would never
	// count us: a link that carries nothing back. The connection is closed first so
	// the dial opens a new one, which such a node admits or refuses.
	if ps.host.Network().Connectedness(id) == network.Connected {
		_ = ps.host.Network().ClosePeer(id)
	}
	p := &Peer{
		id:   id,
		name: name,
	}
	err := ps.dialPeer(id, p)
	p.whenAdded = time.Now()

	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.pendingDialing.Remove(id)
	if err != nil {
		// The peer may have connected inbound while this dial was failing; don't
		// wipe the peerstore of a live registration.
		if _, registered := ps.peers[id]; !registered {
			ps.host.Peerstore().RemovePeer(id)
		}
		return
	}
	if existing := ps.peers[id]; existing != nil {
		// It connected inbound while the outbound dial was in flight; keep the
		// existing registration and discard the streams opened by this dial.
		for _, s := range p.streams {
			s.close()
		}
		return
	}
	if ps.numDynamicLocked() >= ps.cfg.MaxDynamicPeers {
		// Inbound peers took the free slots while this dial was in flight.
		for _, s := range p.streams {
			s.close()
		}
		_ = ps.host.Network().ClosePeer(id)
		ps.host.Peerstore().RemovePeer(id)
		return
	}
	ps.peers[id] = p
	ps.Log().Infof("[peering] added dynamic peer %s", id.String())
}

// _addInboundPeer registers a dynamic peer that came to us: it opened one of our
// streams. Called under the peers mutex. The stream map is initialised so the first
// send opens the protocol streams lazily, as for a static peer.
func (ps *Peers) _addInboundPeer(id peer.ID) *Peer {
	p := &Peer{
		id:                  id,
		isInbound:           true,
		whenAdded:           time.Now(),
		lastLoggedConnected: true,
		streams:             ps.newPeerStreams(id),
	}
	ps.peers[id] = p
	ps.Log().Infof("[peering] added dynamic peer %s (connected to us)", id.String())
	return p
}

const (
	// inboundChurnGrace protects a just-admitted peer from being evicted by the
	// next newcomer. It is also the shortest useful residency: with two dynamic
	// slots a short grace makes the set rotate continuously, since the peer
	// admitted last is always the only one that can be evicted next.
	inboundChurnGrace = 2 * time.Minute
	// inboundChurnInterval caps churn: at most one existing inbound dynamic peer
	// is evicted per interval, however many newcomers arrive at once. It bounds
	// the steady-state churn rate independently of the grace period.
	inboundChurnInterval = time.Minute
)

// _isChurnCooldownLocked reports whether id is barred from triggering a churn.
// Caller holds ps.mutex.
func (ps *Peers) _isChurnCooldownLocked(id peer.ID, now time.Time) bool {
	until, ok := ps.churnCooldown[id]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(ps.churnCooldown, id)
		return false
	}
	return true
}

// isChurnCooldown reports whether id is barred from triggering a churn or from
// being autodialled.
func (ps *Peers) isChurnCooldown(id peer.ID) bool {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	until, ok := ps.churnCooldown[id]
	return ok && time.Now().Before(until)
}

// _setChurnCooldownLocked records id as barred from triggering churn and from
// autopeering for duration. Expired entries are pruned here; at the cap, the
// entry closest to expiry is evicted so a full map cannot silently stop
// recording new cooldowns. Caller holds ps.mutex.
func (ps *Peers) _setChurnCooldownLocked(id peer.ID, now time.Time, duration time.Duration) {
	var oldest peer.ID
	var oldestUntil time.Time
	for p, until := range ps.churnCooldown {
		if !now.Before(until) {
			delete(ps.churnCooldown, p)
			continue
		}
		if oldest == "" || until.Before(oldestUntil) {
			oldest, oldestUntil = p, until
		}
	}
	if _, exists := ps.churnCooldown[id]; !exists && len(ps.churnCooldown) >= churnCooldownMaxEntries {
		delete(ps.churnCooldown, oldest)
	}
	ps.churnCooldown[id] = now.Add(duration)
}

// _makeRoomForInboundPeerLocked evicts one inbound dynamic peer to admit another
// inbound one when the cap is reached. Outbound (autopeered) peers are protected:
// the node chose to dial them, so an attacker cannot replace them with fresh
// inbound identities. If no inbound peer is eligible, the newcomer is refused.
// Among inbound candidates the least active goes first, so a link that carries
// traffic outlives one that does not; the oldest breaks ties. Every peer has a
// grace period, which keeps a newcomer from evicting the peer it just displaced.
// The newcomer is cooled down too, so it cannot cause another eviction
// immediately after reconnecting. Caller holds ps.mutex.
func (ps *Peers) _makeRoomForInboundPeerLocked(newcomer peer.ID) bool {
	now := time.Now()
	if !ps.lastChurn.IsZero() && now.Sub(ps.lastChurn) < inboundChurnInterval {
		return false
	}
	var victim *Peer
	for _, p := range ps.peers {
		if p.isStatic || !p.isInbound || now.Sub(p.whenAdded) < inboundChurnGrace {
			continue
		}
		if victim == nil || _churnBefore(p, victim) {
			victim = p
		}
	}
	if victim == nil {
		return false
	}
	ps.lastChurn = now
	ps._dropPeer(victim, "making room for an inbound peer")
	// The newcomer caused an eviction. Bar it from causing another one for the
	// standard cooldown, otherwise a set of peers reconnecting after a minute can
	// keep rotating the dynamic set even though each is stable enough to survive
	// the churn grace period.
	ps._setChurnCooldownLocked(newcomer, now, churnCooldownDuration)
	return true
}

// _churnBefore reports whether a is a better churn victim than b among inbound
// peers. Activity is measured on transactions that parsed and passed the
// signature check, not on raw gossip frames: a peer flooding transactions
// refused at parsing must not look active.
func _churnBefore(a, b *Peer) bool {
	ac, bc := a.numValidTx.Load()+uint64(a.numIncomingPull), b.numValidTx.Load()+uint64(b.numIncomingPull)
	if ac != bc {
		return ac < bc
	}
	return a.whenAdded.Before(b.whenAdded)
}

// dropPeer terminates a peer's connection and removes it from local tracking.
// For static peers, dropping is a no-op other than logging — static peers are
// trusted by configuration; reconnection is handled by scheduleStaticReconnect
// when libp2p reports the connection lost. Closing a static peer's connection
// here would just trigger an immediate reconnect, masking the underlying
// problem (config / version mismatch / malformed gossip from a misconfigured
// trusted node) which the operator should see in the logs and address.
func (ps *Peers) dropPeer(id peer.ID, reason string) {
	ps.withPeer(id, func(p *Peer) {
		if p != nil {
			ps._dropPeer(p, reason)
		}
	})
}

func (ps *Peers) _dropPeer(p *Peer, reason string) {
	why := ""
	if len(reason) > 0 {
		why = fmt.Sprintf(". Drop reason: '%s'", reason)
	}

	if p.isStatic {
		ps.Log().Warnf("[peering] static peer %s ('%s') triggered drop%s — keeping it (static peers are not dropped)",
			ShortPeerIDString(p.id), p.name, why)
		return
	}
	// A dropped dynamic peer must not immediately return and displace another
	// one. The cooldown is set for every drop, not only churn: a peer dropped for
	// a protocol violation is equally unfit to make a churn decision next second.
	// It also keeps autopeering from redialling the peer until the cooldown ends.
	ps._setChurnCooldownLocked(p.id, time.Now(), churnCooldownDuration)

	for _, s := range p.streams {
		// signal only — the stream's writer goroutine does the teardown, off this lock
		s.close()
	}
	ps.host.Peerstore().RemovePeer(p.id)
	if ps.kademliaDHT != nil {
		ps.kademliaDHT.RoutingTable().RemovePeer(p.id)
	}
	_ = ps.host.Network().ClosePeer(p.id)
	delete(ps.peers, p.id)

	ps.Log().Infof("[peering] dropped dynamic peer %s - %s%s", ShortPeerIDString(p.id), p.name, why)
}

func (ps *Peers) OnReceiveTxBytes(fun func(from peer.ID, txBytes []byte, txIDPrefix base.TransactionID)) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.onReceiveTx = fun
}

func (ps *Peers) OnReceivePullTxRequest(fun func(from peer.ID, txid base.TransactionID)) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.onReceivePullTx = fun
}

// EvidenceValidTx records a peer transaction that parsed and passed the
// signature check. Churn activity is measured on this, not on raw gossip
// frames, so a peer sending an incompatible transaction version cannot look
// active by flooding transactions that are refused before validation.
func (ps *Peers) EvidenceValidTx(id peer.ID) {
	if p := ps.getPeer(id); p != nil {
		p.numValidTx.Add(1)
	}
}

// EvidenceInvalidTx records a transaction refused at parsing because its version
// does not match this node's library, or refused at the signature check. One is
// tolerated; after invalidTxLimit within invalidTxWindow the peer is on an
// incompatible version or is sending forged copies, so it is dropped and barred
// from churning for the flap cooldown.
func (ps *Peers) EvidenceInvalidTx(id peer.ID) {
	ps.withPeer(id, func(p *Peer) {
		if p == nil || p.isStatic {
			return
		}
		now := time.Now()
		if now.Sub(p.invalidTxSince) > invalidTxWindow {
			p.invalidTxSince = now
			p.numInvalidTx = 0
		}
		p.numInvalidTx++
		if p.numInvalidTx < invalidTxLimit {
			return
		}
		ps._dropPeer(p, "repeated invalid transactions")
		ps._setChurnCooldownLocked(id, now, churnFlapCooldown)
	})
}

func (ps *Peers) _getPeer(id peer.ID) *Peer {
	if ret, ok := ps.peers[id]; ok {
		return ret
	}
	return nil
}

func (ps *Peers) getPeer(id peer.ID) *Peer {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps._getPeer(id)
}

func (ps *Peers) knownPeer(id peer.ID, ifExists func(p *Peer)) (known, static bool) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	var p *Peer
	if p, known = ps.peers[id]; known {
		static = p.isStatic
		if ifExists != nil {
			ifExists(p)
		}
	}
	return
}

// streamLimiter returns the peer's limiter in the given field, set at first use. A peer not
// registered yet, whose dial from here is in flight, gets one for the stream alone.
func (ps *Peers) streamLimiter(id peer.ID, field func(p *Peer) **rate.Limiter, perSecond, burst int) *rate.Limiter {
	ret := rate.NewLimiter(rate.Limit(perSecond), burst)
	ps.knownPeer(id, func(p *Peer) {
		if l := field(p); *l == nil {
			*l = ret
		} else {
			ret = *l
		}
	})
	return ret
}

// admitStream decides whether a gossip, pull or connectivity stream from id is
// accepted, admitting id as an inbound dynamic peer when it is new. A peer is
// admitted when it opens one of our streams, not when it connects: a node opens
// them only to peers it counts, while the connections the discovery DHT keeps
// never carry one. Admitting on connection let such connections take slots on
// one side only, links that carried nothing and could fill a small node's slots.
//
// Registered peers and peers with our outbound dial in flight (registered once
// the dial returns, after the remote may already have opened streams) are
// accepted as they are. A newcomer needs a free slot among those peers may take:
// all but a quarter, which is kept for peers this node dials, so inbound peers
// can never be all of its links. Short of one, an inbound peer is churned out;
// failing that, or when the newcomer is in cooldown, the stream is refused and
// the connection stays open, so the newcomer keeps its discovery DHT through us.
func (ps *Peers) admitStream(id peer.ID) bool {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	if _, registered := ps.peers[id]; registered || ps.pendingDialing.Contains(id) {
		return true
	}
	if !ps.isAutopeeringEnabled() {
		ps.streamsRefused.Inc()
		return false
	}
	numInbound := 0
	for _, p := range ps.peers {
		if p.isInbound && !p.isStatic {
			numInbound++
		}
	}
	maxInbound := ps.cfg.MaxDynamicPeers - ps.cfg.MaxDynamicPeers/4
	if ps.numDynamicOrPendingLocked() >= ps.cfg.MaxDynamicPeers || numInbound >= maxInbound {
		// A peer that was evicted, that disappeared right after admission, or that
		// was itself admitted by churning another peer must not evict another one:
		// otherwise a small set of redialling peers keeps the set rotating and a
		// flapping peer keeps displacing healthy ones.
		if ps._isChurnCooldownLocked(id, time.Now()) || !ps._makeRoomForInboundPeerLocked(id) {
			ps.streamsRefused.Inc()
			return false
		}
	}
	ps._addInboundPeer(id)
	return true
}

// dropIdlePeers drops the dynamic peers holding a link on our side only: the other
// side refused our streams or never counted us. A peer that has sent nothing within
// firstMsgTimeout of being added never started, and one that has sent nothing for
// idlePeerTimeout since its last message has stopped. Dropping frees the slot, and
// the cooldown that every drop sets keeps autopeering from dialling it straight back.
func (ps *Peers) dropIdlePeers() {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	now := time.Now()
	for _, p := range ps.peers {
		switch {
		case p.isStatic:
		case p.lastMsgTime.IsZero() && now.Sub(p.whenAdded) > firstMsgTimeout:
			ps._dropPeer(p, fmt.Sprintf("nothing received within %v of admission", firstMsgTimeout))
		case !p.lastMsgTime.IsZero() && now.Sub(p.lastMsgTime) > idlePeerTimeout:
			ps._dropPeer(p, fmt.Sprintf("nothing received for %v", idlePeerTimeout))
		}
	}
}

func (ps *Peers) withPeer(id peer.ID, fun func(p *Peer)) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	fun(ps._getPeer(id))
}

func (ps *Peers) forEachPeerRLock(fun func(p *Peer) bool) {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	for _, p := range ps.peers {
		if !fun(p) {
			return
		}
	}
}

func (ps *Peers) getPeerIDs() []peer.ID {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return maps.Keys(ps.peers)
}

func (ps *Peers) PeerName(id peer.ID) string {
	p := ps.getPeer(id)
	if p == nil {
		return "(unknown peer)"
	}
	return p.name
}

// _isAlive reports whether libp2p currently considers the peer connected.
// Single source of truth — no local mirror, no timing thresholds.
func (ps *Peers) _isAlive(p *Peer) bool {
	return ps.host.Network().Connectedness(p.id) == network.Connected
}

// _isDead is the negation of _isAlive for dynamic peers; static peers are never
// considered dead (we keep retrying via scheduleStaticReconnect).
func (ps *Peers) _isDead(p *Peer) bool {
	return !p.isStatic && !ps._isAlive(p)
}

func (ps *Peers) IsAlive(id peer.ID) (isAlive bool) {
	ps.withPeer(id, func(p *Peer) {
		if p != nil {
			isAlive = ps._isAlive(p)
		}
	})
	return
}

const (
	sendMsgTimeout  = 4 * time.Second
	redialTimeout   = 2 * time.Second
	sendMsgMaxTries = 2 // one initial + one retry after redial

	// sendQueueCapacity bounds the outgoing backlog per peer per protocol.
	//
	// Sending is inherently slower than producing: every transaction is relayed to every peer, so
	// gossip upload is roughly (number of peers) times ingest, and libp2p's Write blocks on the
	// stream's flow-control window whenever the link cannot absorb that. Without a bound the excess
	// piles up — as goroutines, and once they were bounded, as goroutines waiting on the stream's
	// write lock. Neither is a queue anyone chose the size of.
	//
	// So the backlog is explicit and shallow. Shallow because a message that has waited longer than
	// a slot is not worth sending: the receiver has long since pulled the transaction by other
	// means. 64 is a burst absorber, not a buffer — on a healthy link it never fills, and on a
	// saturated one it shifts the loss from "whatever the runtime happened to keep" to a counted,
	// deliberate drop.
	sendQueueCapacity = 64
)

// newPeerStreams creates the outgoing stream slots of a peer, one per protocol this node sends on.
func (ps *Peers) newPeerStreams(id peer.ID) map[protocol.ID]*peerStream {
	ret := map[protocol.ID]*peerStream{
		ps.lppProtocolPull:         ps.newPeerStream(id, ps.lppProtocolPull),
		ps.lppProtocolGossip:       ps.newPeerStream(id, ps.lppProtocolGossip),
		ps.lppProtocolConnectivity: ps.newPeerStream(id, ps.lppProtocolConnectivity),
	}
	if ps.cfg.IsDAGStore {
		ret[ps.lppProtocolDAGStore] = ps.newPeerStream(id, ps.lppProtocolDAGStore)
	}
	return ret
}

// newPeerStream creates an outgoing stream slot and starts its single writer goroutine.
func (ps *Peers) newPeerStream(peerID peer.ID, protocolID protocol.ID) *peerStream {
	s := &peerStream{
		out:  make(chan []byte, sendQueueCapacity),
		done: make(chan struct{}),
	}
	go ps.runStreamWriter(peerID, protocolID, s)
	return s
}

// close stops the stream's writer goroutine. Idempotent.
func (s *peerStream) close() {
	s.closeOnce.Do(func() {
		if s.done != nil {
			close(s.done)
		}
	})
}

// runStreamWriter is the only goroutine that writes to this stream. Draining the backlog one
// message at a time is what serializes writes, so no lock is needed for that any more, and a slow
// peer costs one parked goroutine instead of one per queued message.
//
// It also owns tearing the stream down on the way out. That has to happen here rather than on the
// drop path: dropping a peer runs under the global peers lock, and the stream lock can be held by a
// write for as long as the send timeout, which would stall every other peer's sends behind it.
func (ps *Peers) runStreamWriter(peerID peer.ID, protocolID protocol.ID, s *peerStream) {
	defer ps.clearPeerStream(s)

	ctxStop := ps.stoppedCtx
	if ctxStop == nil {
		ctxStop = ps.Ctx()
	}
	for {
		select {
		case <-ctxStop.Done():
			return
		case <-s.done:
			return
		case data := <-s.out:
			// the peer may have been dropped while this message sat in the backlog; spending the
			// write timeout on a peer that is gone only delays the writer's exit
			select {
			case <-s.done:
				return
			default:
			}
			ps.writeMsgBytes(peerID, protocolID, s, data)
		}
	}
}

// sendMsgBytesOut queues one message for the peer. It never blocks: when the backlog is full the
// message is dropped and counted, which is the load shedding this path is expected to do — gossip
// and pull requests are both re-derivable (the transaction is pulled again, the pull is retried).
// Returns whether the message was accepted; an accepted message is written unless the connection
// fails under it.
func (ps *Peers) sendMsgBytesOut(peerID peer.ID, protocolID protocol.ID, data []byte) bool {
	var ps_ *peerStream
	ps.withPeer(peerID, func(p *Peer) {
		if p != nil {
			ps_ = p.streams[protocolID]
		}
	})
	if ps_ == nil || ps_.out == nil {
		return false
	}
	select {
	case ps_.out <- data:
		return true
	default:
		ps.outMsgDroppedCounter.Inc()
		return false
	}
}

// writeMsgBytes performs the actual write. Called only from the stream's writer goroutine.
func (ps *Peers) writeMsgBytes(peerID peer.ID, protocolID protocol.ID, s *peerStream, data []byte) bool {
	// Transient stream failures (QUIC idle timeout, peer restart, one-sided reset) are
	// expected; redial once and retry before returning failure. This avoids the drop-peer
	// cycle triggered whenever a stream reset occurs on an otherwise-healthy peer.
	for attempt := 0; attempt < sendMsgMaxTries; attempt++ {
		if err := ps.ensurePeerStream(peerID, protocolID, s); err != nil {
			return false
		}
		if ps.writeFrameToPeerStream(s, data) {
			ps.outMsgCounter.Inc()
			return true
		}
		// write failed — clear the cached stream so the next iteration redials
		ps.clearPeerStream(s)
	}
	return false
}

var errStreamPaused = errors.New("stream reopened too often, paused")

// allowReopen records one stream (re)open and reports whether it may go ahead. Past
// maxStreamReopens within a window the stream pauses; the pause doubles while the
// limit keeps being hit and resets after a window within it. The messages sent in a
// pause are dropped: they would be lost on a refused stream anyway.
func (s *peerStream) allowReopen(now time.Time) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if now.Before(s.pausedUntil) {
		return false
	}
	if now.Sub(s.reopenWindowStart) > streamReopenWindow {
		if s.reopens <= maxStreamReopens {
			s.pause = 0
		}
		s.reopenWindowStart, s.reopens = now, 0
	}
	s.reopens++
	if s.reopens <= maxStreamReopens {
		return true
	}
	s.pause = min(max(2*s.pause, minStreamPause), maxStreamPause)
	s.pausedUntil = now.Add(s.pause)
	// the next window starts when the pause ends, so the pause cannot reset itself
	s.reopenWindowStart, s.reopens = s.pausedUntil, 0
	return false
}

// ensurePeerStream opens a new stream only when the cached one is absent.
func (ps *Peers) ensurePeerStream(peerID peer.ID, protocolID protocol.ID, s *peerStream) error {
	s.mutex.RLock()
	present := s.stream != nil
	s.mutex.RUnlock()
	if present {
		return nil
	}
	if !s.allowReopen(time.Now()) {
		ps.outMsgPausedCounter.Inc()
		return errStreamPaused
	}
	// a banned peer is not dialled again on every message: NewStream would
	// reconnect it only to fail the negotiation once more
	if ps.isOtherLedger(peerID) {
		return errOtherLedger
	}
	newStream, err := ps.NewStream(peerID, protocolID, redialTimeout)
	if err != nil {
		// the dagstore protocol is optional: a node of this ledger built without it refuses it
		if errors.Is(err, multistream.ErrNotSupported[protocol.ID]{}) && protocolID != ps.lppProtocolDAGStore {
			ps.banOtherLedger(peerID, protocolID)
			return errOtherLedger
		}
		return err
	}
	s.mutex.Lock()
	old := s.stream
	s.stream = newStream
	s.mutex.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

// writeFrameToPeerStream writes one framed message to the given peerStream under its write lock,
// with a wall-clock timeout. Serializing per-stream writes avoids interleaving when multiple
// goroutines target the same peer+protocol.
func (ps *Peers) writeFrameToPeerStream(s *peerStream, data []byte) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	// Capture the stream under the lock: clearPeerStream may nil s.stream concurrently, and a
	// concurrently-closed stream yields a write error rather than a nil deref.
	stream := s.stream
	if stream == nil {
		return false
	}
	// The write deadline is what actually bounds the call. libp2p's Write blocks on the stream's
	// flow-control window, so a peer that stops reading parks the writer for as long as it likes.
	// A timeout that only abandons a helper goroutine does not stop such a write: the goroutine stays
	// parked, and under gossip load (one send per alive peer per transaction) they accumulate without
	// bound. A failure to arm the deadline means the stream is already unusable.
	if err := stream.SetWriteDeadline(time.Now().Add(sendMsgTimeout)); err != nil {
		return false
	}
	if err := writeFrame(stream, data); err != nil {
		// Reset, not Close: the deadline can cut a frame in half, leaving the peer's reader waiting for
		// a body that will never come, and Close only shuts down the write side. The caller clears the
		// cached stream and redials.
		_ = stream.Reset()
		return false
	}
	return true
}

// clearPeerStream nils the cached stream and closes the old one. Called on write failure
// so that the next send attempt will open a fresh stream.
func (ps *Peers) clearPeerStream(s *peerStream) {
	s.mutex.Lock()
	old := s.stream
	s.stream = nil
	s.mutex.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

// sendMsgBytesOutMulti queues the message for every target. Each peer has its own backlog and its
// own writer, so the peers are still independent — a stalled one no longer holds up the others, and
// no longer costs a goroutine per message it cannot take.
func (ps *Peers) sendMsgBytesOutMulti(peerIDs []peer.ID, protocolID protocol.ID, data []byte) {
	for _, id := range peerIDs {
		ps.sendMsgBytesOut(id, protocolID, data)
	}
}

func (ps *Peers) GetPeersInfo() *api.PeersInfo {
	ret := &api.PeersInfo{
		HostID: ps.host.ID().String(),
		Peers:  make([]api.PeerInfo, 0),
	}

	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	for _, p := range ps.peers {
		pi := api.PeerInfo{
			ID:              p.id.String(),
			IsStatic:        p.isStatic,
			IsAlive:         ps._isAlive(p),
			WhenAdded:       p.whenAdded.UnixNano(),
			NumIncomingPull: p.numIncomingPull,
			NumIncomingTx:   p.numIncomingTx,
		}
		if rtt := p.lastRTTNs.Load(); rtt > 0 {
			pi.RTTMs = float64(rtt) / float64(time.Millisecond)
		}
		pi.MultiAddresses = make([]string, 0)
		for _, ma := range ps.host.Peerstore().Addrs(p.id) {
			pi.MultiAddresses = append(pi.MultiAddresses, ma.String())
		}
		ret.Peers = append(ret.Peers, pi)
	}

	return ret
}

// numDynamicLocked counts registered dynamic peers. Caller holds ps.mutex.
func (ps *Peers) numDynamicLocked() int {
	n := 0
	for _, p := range ps.peers {
		if !p.isStatic {
			n++
		}
	}
	return n
}

// numDynamicOrPendingLocked counts the dynamic peers occupying a slot: registered
// ones plus outbound dials still in flight. A pending dial that connected inbound
// in the meantime is counted once. Caller holds ps.mutex (a read lock suffices).
func (ps *Peers) numDynamicOrPendingLocked() int {
	n := ps.numDynamicLocked()
	for id := range ps.pendingDialing {
		if _, registered := ps.peers[id]; !registered {
			n++
		}
	}
	return n
}

// NumAlive returns counts of alive static / dynamic peers and pull targets.
// "Alive" is libp2p-Connectedness-driven (see _isAlive).
func (ps *Peers) NumAlive() (aliveStatic, aliveDynamic int) {
	ps.forEachPeerRLock(func(p *Peer) bool {
		if ps._isAlive(p) {
			if p.isStatic {
				aliveStatic++
			} else {
				aliveDynamic++
			}
		}
		return true
	})
	return
}

// peerIDsAlive returns IDs of peers libp2p reports as connected. Used by gossip
// to pick recipients (a peer that just disconnected won't be in the list).
func (ps *Peers) peerIDsAlive(except ...peer.ID) []peer.ID {
	ret := make([]peer.ID, 0)
	ps.forEachPeerRLock(func(p *Peer) bool {
		if len(except) > 0 && p.id == except[0] {
			return true
		}
		if ps._isAlive(p) {
			ret = append(ret, p.id)
		}
		return true
	})
	return ret
}

// evidenceMessage stamps the per-Peers "last incoming message" timestamp.
// Called by gossip and pull receive paths; drives the disconn_log_loop's
// "node is DISCONNECTED from network" warning.
func (ps *Peers) evidenceMessage() {
	ps.lastMsgReceived.Store(time.Now().UnixNano())
}

const (
	peerRTTInterval = 5 * time.Second
	peerRTTTimeout  = 4 * time.Second // bounded so a slow/dead peer doesn't stall the cycle
)

// measurePeerRTTs takes one ping RTT sample from every alive peer in parallel
// and stores it on the Peer struct (atomic, lock-free reads). Failures leave
// the previous sample untouched.
func (ps *Peers) measurePeerRTTs() {
	alive := ps.peerIDsAlive()
	if len(alive) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, id := range alive {
		wg.Add(1)
		go func(pid peer.ID) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ps.stoppedCtx, peerRTTTimeout)
			defer cancel()
			select {
			case res, ok := <-ps.pingService.Ping(ctx, pid):
				if !ok || res.Error != nil {
					return
				}
				ps.mutex.RLock()
				p, found := ps.peers[pid]
				ps.mutex.RUnlock()
				if found {
					p.lastRTTNs.Store(int64(res.RTT))
				}
			case <-ctx.Done():
			}
		}(id)
	}
	wg.Wait()
}

// DurationSinceLastMessageFromPeer is the silence since the last incoming gossip, pull or
// connectivity message; before Run it is 0.
func (ps *Peers) DurationSinceLastMessageFromPeer() time.Duration {
	if ps.lastMsgReceived.Load() == 0 {
		return 0
	}
	return time.Since(time.Unix(0, ps.lastMsgReceived.Load()))
}

// IsConnectedToNetwork returns true if libp2p reports at least one peer
// currently connected. After the heartbeat protocol was removed, this is the
// authoritative "node has a working connection to the network" signal — the
// previous traffic-timestamp proxy is too quiet on low-load networks (e.g. a
// pair of just-restarted nodes with no transactions to gossip).
func (ps *Peers) IsConnectedToNetwork() bool {
	connected := false
	ps.forEachPeerRLock(func(p *Peer) bool {
		if ps._isAlive(p) {
			connected = true
			return false
		}
		return true
	})
	return connected
}
