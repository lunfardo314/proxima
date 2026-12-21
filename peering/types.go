package peering

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	dht "github.com/libp2p/go-libp2p-kad-dht"
	p2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/discovery/routing"
	"github.com/libp2p/go-libp2p/p2p/protocol/ping"
	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/set"
	"github.com/multiformats/go-multiaddr"
	"github.com/spf13/viper"
	"golang.org/x/time/rate"
)

type (
	environment interface {
		global.NodeGlobal
	}

	Config struct {
		HostIDPrivateKey ed25519.PrivateKey
		HostID           peer.ID
		HostPort         int
		// HostExternalIPs are operator-declared public IPs the node advertises itself
		// at (peering.host.external_addresses), at HostPort. Needed when the node is
		// reachable through NAT/port mapping and its public IP is on no local interface,
		// so neither interface enumeration nor observed-address discovery can find it.
		HostExternalIPs    []net.IP
		PreConfiguredPeers map[string]_multiaddr // name -> PeerAddr. Static peers used also for bootstrap
		// MaxDynamicPeers is the maximum number of dynamic peers, whether dialled
		// by autopeering or admitted when they opened a stream to us. Zero disables
		// autopeering, in which case no dynamic peer is admitted either; a positive
		// value below minDynamicPeers is raised to it. A quarter of the slots is kept
		// for peers this node dials. When the slots peers may take are full, an
		// inbound newcomer churns one existing inbound peer rather than being locked
		// out; outbound peers are protected (see _makeRoomForInboundPeerLocked).
		MaxDynamicPeers int
		// Node info
		IgnoreAllPullRequests                 bool
		AcceptPullRequestsFromStaticPeersOnly bool
		// AllowLocalIPs defines if local IPs are allowed to be used for autopeering.
		AllowLocalIPs bool `default:"false" usage:"allow local IPs to be used for autopeering"`

		// disable Quicreuse
		DisableQuicreuse bool

		// ConnectivityDisabled disables the lppConnectivity network-mapping overlay
		// (peering.connectivity.disable). Default false (= enabled).
		ConnectivityDisabled bool

		// DAGStores (peering.dagstores) names the static peers that are trusted dagstores: the node
		// pushes them every transaction it takes in and answers their lineage requests.
		DAGStores []string
		// Feeders (peering.feeders) names, on a dagstore, the static peers it takes pushes and
		// lineage replies from.
		Feeders []string
		// IsDAGStore is set by the dagstore process itself, not by node configuration: it opens the
		// dagstore protocol's stream to every peer, for its heartbeat.
		IsDAGStore bool
	}

	_multiaddr struct {
		addrString string
		multiaddr.Multiaddr
	}

	Peers struct {
		environment
		// dummyGossip, set only on a dummy, receives the gossip instead of the network: tests
		// connect nodes of one process through it
		dummyGossip func(txBytes []byte, txid base.TransactionID)

		mutex      sync.RWMutex
		cfg        *Config
		stopOnce   sync.Once
		stoppedCtx context.Context    // child of env.Ctx(); cancelled by Stop().
		stop       context.CancelFunc // cancels stoppedCtx; used by background goroutines (e.g. scheduleStaticReconnect) to bail when peering is shutting down even if env's ctx is still alive (e.g. across tests).
		host       host.Host
		// pingService runs the libp2p /ipfs/ping/1.0.0 protocol on the host
		// (responds to incoming pings, used to measure outgoing RTT).
		pingService      *ping.PingService
		kademliaDHT      *dht.IpfsDHT // not nil if autopeering is enabled
		routingDiscovery *routing.RoutingDiscovery
		peers            map[peer.ID]*Peer // except self/host
		// staticPeers maps preconfigured peer IDs to their multiaddr — used to
		// distinguish "static" from "dynamic" and (eventually) for re-bootstrap
		// after restart. The Peer struct in `peers` is the source of truth for
		// connection state; this map is metadata only.
		staticPeers     map[peer.ID]multiaddr.Multiaddr
		lastMsgReceived atomic.Int64
		// reconnecting tracks in-flight static-peer reconnect goroutines so duplicate
		// dial attempts (e.g. simultaneous Notifiee.Disconnected + initial-dial
		// failure) don't spawn parallel dials for the same peer. Guarded by mutex.
		reconnecting set.Set[peer.ID]
		// pendingDialing tracks dynamic peers with an outbound autopeering dial in
		// flight. A pending dial reserves a slot against MaxDynamicPeers before it
		// completes, so a discovery tick cannot start more dials than the cap while
		// earlier ones are still connecting. Guarded by mutex.
		pendingDialing set.Set[peer.ID]
		// lastChurn is when an existing inbound dynamic peer was last evicted to
		// admit another inbound one. It rate-limits churn so a burst of newcomers,
		// or an evicted peer redialling at once, cannot flush the peer set. Guarded
		// by mutex.
		lastChurn time.Time
		// otherLedger holds the peers found not to speak this node's protocols,
		// each until its ban expires: a node of another ledger, typically one left
		// running from before a reset. Its connections are closed at once and it is
		// never registered while banned. Guarded by mutex.
		otherLedger map[peer.ID]time.Time
		// churnCooldown holds peers that must not trigger another churn, each until
		// its cooldown expires: a peer evicted for churn, one that vanished right
		// after admission, or one admitted by churning another peer. Without it a
		// small set of redialling peers keeps the set rotating, and a peer that
		// connects and immediately disappears (for example one on another ledger
		// that closes before the protocol check) keeps evicting healthy peers.
		// Inbound, a cooled-down peer may still use a free slot; autopeering does
		// not redial it until the cooldown expires. Guarded by mutex.
		churnCooldown map[peer.ID]time.Time

		// on receive handlers
		onReceiveTx     func(from peer.ID, txBytes []byte, txIDPrefix base.TransactionID)
		onReceivePullTx func(from peer.ID, txid base.TransactionID)
		// dagstore relations (dagstore.go): resolved from Config.DAGStores and Config.Feeders
		dagStores           set.Set[peer.ID]
		feeders             set.Set[peer.ID]
		onDAGStoreHeartbeat func(from peer.ID, trusted bool, hb DAGStoreHeartbeat)
		onPullLRB           func(from peer.ID)
		onPullBranchList    func(from peer.ID, fromSlot, toSlot uint32)
		onLRBReply          func(from peer.ID, r LRBReply)
		onBranchListReply   func(from peer.ID, r BranchListReply)
		onPullOracleData    func(from peer.ID, branch base.TransactionID)
		onOracleData        func(from peer.ID, branch base.TransactionID, data []byte)
		// lpp protocol names
		lppProtocolGossip       protocol.ID
		lppProtocolPull         protocol.ID
		lppProtocolConnectivity protocol.ID
		lppProtocolDAGStore     protocol.ID
		rendezvousString        string
		// connMap holds the latest received PeerConnections record per origin
		// (keyed by origin masked name). Guarded by connMutex. See connectivity.go.
		connMutex  sync.RWMutex
		connMap    map[string]connEntry
		ownConnSeq uint64 // monotone seq for this node's own emitted records
		// cached derived distance matrix, lazily recomputed on read (see connectivity_matrix.go)
		connMatrixMutex    sync.Mutex
		connMatrix         *api.ConnectivityMatrix
		connMatrixComputed time.Time
		metrics
	}
	peersStats struct {
		peersAll    int
		peersStatic int
		peersDead   int
		peersAlive  int
		// outQueueMaxLen is the deepest outgoing backlog across all peers and protocols. It rises
		// before proxima_peering_outMsgDropped starts moving, so it is the early warning that the
		// send path is falling behind.
		outQueueMaxLen int
	}

	// peerStream is one outgoing stream to one peer for one protocol, plus the bounded backlog
	// feeding it. Exactly one writer goroutine (runStreamWriter) drains `out` and owns the actual
	// writing, so senders never block and never spawn a goroutine per message.
	peerStream struct {
		mutex  sync.RWMutex
		stream network.Stream
		// Reopen back-off, guarded by mutex. A stream the other side keeps refusing
		// fails on the write after it is opened, so without a pause the writer opens a
		// new one for every message. Reopens are counted per window; past the limit
		// the stream pauses, and the pause doubles while the refusals go on.
		reopenWindowStart time.Time
		reopens           int
		pause             time.Duration
		pausedUntil       time.Time

		out       chan []byte   // bounded backlog; nil for a peerStream whose writer was never started
		done      chan struct{} // closed when the peer is dropped, to stop the writer
		closeOnce sync.Once
	}

	Peer struct {
		id                  peer.ID
		name                string
		streams             map[protocol.ID]*peerStream
		isStatic            bool // statically pre-configured (manual peering)
		isInbound           bool // dynamic peer whose connection the remote side opened
		isDAGStore          bool // advertised the dagstore role by heartbeat; gets no gossip
		whenAdded           time.Time
		lastLoggedConnected bool // dedups CONNECTED/LOST CONNECTION log lines
		// lastMsgTime is when the peer last sent us anything: gossip, a pull request or
		// a connectivity record. A dynamic peer silent for idlePeerTimeout is a dead
		// link and is dropped. Guarded by ps.mutex.
		lastMsgTime time.Time
		// msg counters
		numIncomingPull int
		// numIncomingTx counts raw gossip frames, including transactions refused
		// at parsing. Churn activity uses numValidTx instead.
		numIncomingTx int
		// numValidTx counts transactions that parsed and passed the signature
		// check. It is the activity measure for churn victim selection, so a peer
		// flooding transactions from an incompatible version cannot look active.
		// Atomic: it is updated on the per-transaction hot path without ps.mutex
		// and read during churn.
		numValidTx atomic.Uint64
		// Repeated invalid transactions (another transaction version, or failing the
		// signature check) identify a peer on an incompatible software version or one
		// sending forged copies; it is dropped once the burst threshold is reached.
		// The window resets after invalidTxWindow.
		numInvalidTx   int
		invalidTxSince time.Time
		// lastRTTNs is the most recent ping RTT in nanoseconds; 0 = no measurement yet.
		// Updated by the peer_rtt_loop, read by GetPeersInfo. Atomic for lock-free reads.
		lastRTTNs atomic.Int64
		// the pace of incoming gossip and pull frames, one per peer: a peer opening several streams
		// shares it among them. Set at the first stream, guarded by ps.mutex.
		gossipLimiter *rate.Limiter
		pullLimiter   *rate.Limiter
	}
)

const Name = "peers"

const (
	// protocol name templates. Last component is first 8 bytes of ledger constraint library hash, interpreted as bigendian uint64
	// Peering is only possible between same versions of the ledger.
	// Nodes with different versions of the ledger constraints will just ignore each other
	lppProtocolGossip       = "/proxima/gossip/%d"
	lppProtocolPull         = "/proxima/pull/%d"
	lppProtocolConnectivity = "/proxima/connectivity/%d"

	// A peer that does not support these protocols is on another ledger. The
	// libp2p connection itself is version-blind, so such a peer would otherwise
	// stay connected, counted alive, holding a slot and failing a stream
	// negotiation on every message. It is dropped and remembered for this long,
	// which covers its redial backoff many times over, so its redials are closed
	// at once without a log line.
	otherLedgerBanDuration   = 10 * time.Minute
	otherLedgerBanMaxEntries = 10_000

	// A peer that was evicted for churn, or that disconnected within
	// churnFlapWindow of admission, may not trigger another churn for a while,
	// and autopeering does not redial it until the cooldown expires. An inbound
	// connection is still admitted when a dynamic slot is free; only eviction of
	// an existing peer is barred. A churned peer only needs to be kept from
	// redialling straight back, but a peer that vanished immediately is unstable
	// and gets the longer flap cooldown: it keeps reconnecting and cannot be
	// allowed to evict a healthy peer on every attempt.
	churnCooldownDuration   = 10 * time.Minute
	churnFlapCooldown       = time.Hour
	churnCooldownMaxEntries = 10_000
	churnFlapWindow         = 5 * time.Second

	// A peer on another transaction version is refused at parsing on every
	// transaction it sends; an honest peer never relays a transaction failing the
	// signature check. A single one is tolerated as rollout noise; a peer that
	// exceeds the limit within the window is dropped and gets the flap cooldown.
	invalidTxWindow = time.Minute
	invalidTxLimit  = 10

	// minDynamicPeers is the smallest positive max_dynamic_peers taken. Below it a
	// node loses its only links to churn and dead peers too easily, while a few more
	// peers cost little: upload grows with peers times the network's traffic.
	minDynamicPeers = 4

	// idlePeerTimeout: a dynamic peer that has sent nothing for this long is dropped.
	// A peer that counts us as its peer sends connectivity records every 15 s and
	// relays every slot's sequencer transactions, so silence this long means the
	// other side does not count us: a link that only one side holds, which would
	// otherwise keep a slot on our side forever. Long enough that a peer which
	// sends no connectivity records survives a network that goes quiet for a while.
	idlePeerTimeout = 5 * time.Minute

	// firstMsgTimeout: a dynamic peer that has sent nothing at all this long after
	// being added is dropped. A peer that counts us starts relaying within seconds,
	// so a peer still silent after a minute never will, and waiting the full
	// idlePeerTimeout would keep its slot for nothing.
	firstMsgTimeout = time.Minute

	// A stream reopened more than maxStreamReopens times within streamReopenWindow
	// is paused, from minStreamPause doubling up to maxStreamPause. A healthy
	// stream opens once and stays open; the pause catches a peer that refuses
	// every stream we open. Kept short because a static peer that restarts is
	// unreachable to our gossip for the length of the pause.
	streamReopenWindow = 10 * time.Second
	maxStreamReopens   = 3
	minStreamPause     = time.Second
	maxStreamPause     = 30 * time.Second

	logPeersEvery = 10 * time.Second
)

// ReadConfig reads the peering configuration (the peering.* keys) from viper. A process that sets
// fields no key covers, such as IsDAGStore, reads it here and passes it to New.
func ReadConfig() (*Config, error) {
	cfg := &Config{
		PreConfiguredPeers: make(map[string]_multiaddr),
	}
	cfg.HostPort = viper.GetInt("peering.host.port")
	if cfg.HostPort == 0 {
		return nil, fmt.Errorf("peering.host.port: wrong port")
	}
	for _, s := range viper.GetStringSlice("peering.host.external_addresses") {
		ip := net.ParseIP(s)
		if ip == nil {
			return nil, fmt.Errorf("peering.host.external_addresses: invalid IP %q", s)
		}
		cfg.HostExternalIPs = append(cfg.HostExternalIPs, ip)
	}
	pkStr := viper.GetString("peering.host.id_private_key")
	pkBin, err := hex.DecodeString(pkStr)
	if err != nil {
		return nil, fmt.Errorf("host.id_private_key: wrong id private key: %v", err)
	}
	if len(pkBin) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("host.private_key: wrong host id private key size")
	}
	cfg.HostIDPrivateKey = pkBin

	encodedHostID := viper.GetString("peering.host.id")
	cfg.HostID, err = peer.Decode(encodedHostID)
	if err != nil {
		return nil, fmt.Errorf("can't decode host id: %v", err)
	}
	privKey, err := p2pcrypto.UnmarshalEd25519PrivateKey(cfg.HostIDPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("UnmarshalEd25519PrivateKey: %v", err)
	}

	if !cfg.HostID.MatchesPrivateKey(privKey) {
		return nil, fmt.Errorf("config: host private key does not match hostID")
	}

	peerNames := util.KeysSorted(viper.GetStringMap("peering.peers"), func(k1, k2 string) bool {
		return k1 < k2
	})

	for _, peerName := range peerNames {
		addrString := viper.GetString("peering.peers." + peerName)
		maddr, err := multiaddr.NewMultiaddr(addrString)
		if err != nil {
			return nil, fmt.Errorf("can't parse multiaddress: %w", err)
		}
		cfg.PreConfiguredPeers[peerName] = _multiaddr{
			addrString: addrString,
			Multiaddr:  maddr,
		}
	}

	cfg.MaxDynamicPeers = viper.GetInt("peering.max_dynamic_peers")
	if cfg.MaxDynamicPeers < 0 {
		cfg.MaxDynamicPeers = 0
	}
	if cfg.MaxDynamicPeers > 0 && cfg.MaxDynamicPeers < minDynamicPeers {
		cfg.MaxDynamicPeers = minDynamicPeers
	}

	cfg.IgnoreAllPullRequests = viper.GetBool("peering.ignore_pull_requests")
	cfg.AcceptPullRequestsFromStaticPeersOnly = viper.GetBool("peering.pull_requests_from_static_peers_only")
	cfg.AllowLocalIPs = viper.GetBool("peering.allow_local_ips")

	cfg.DisableQuicreuse = viper.GetBool("peering.disable_quicreuse")

	// connectivity overlay enabled by default; "disable" key means missing/zero == enabled
	cfg.ConnectivityDisabled = viper.GetBool("peering.connectivity.disable")
	cfg.DAGStores = viper.GetStringSlice("peering.dagstores")
	cfg.Feeders = viper.GetStringSlice("peering.feeders")
	return cfg, nil
}
