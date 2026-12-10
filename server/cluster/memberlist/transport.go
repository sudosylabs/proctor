// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package memberlist

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	hashimemberlist "github.com/hashicorp/memberlist"

	"github.com/sudosylabs/proctor/server/cluster"
)

const (
	wireProtocolVersion       = 1
	supportedProtocolMin      = wireProtocolVersion
	supportedProtocolMax      = wireProtocolVersion
	maximumDecryptionKeys     = 8
	maximumConfiguredSeeds    = 32
	maximumJoinCandidates     = 64
	maximumJoinAttemptsPerRun = 3
	maxWireBytes              = cluster.MaxMessageBytes + 4096
	// packetOverheadBytes leaves room in memberlist's UDP buffer for its
	// message tag, label, compound header and encryption.
	packetOverheadBytes = 128
)

// Config configures the transport. EncryptionKey encrypts; DecryptionKeys are
// fallbacks accepted during a key rotation. Every key is 16, 24 or 32 bytes.
// BindAddress and AdvertiseAddress are host:port.
type Config struct {
	NodeID             string
	BindAddress        string
	AdvertiseAddress   string
	EncryptionKey      []byte
	DecryptionKeys     [][]byte
	SeedAddresses      []string
	Discovery          cluster.DiscoveryStore
	DiscoveryTTL       time.Duration
	DiscoveryHeartbeat time.Duration
	ServerVersion      string
	AllowPublicBind    bool
	RequireNonLoopback bool
	Logger             cluster.Logger
	Metrics            cluster.Metrics
}

type state uint8

const (
	stateCreated state = iota
	stateStarted
	stateStopping
	stateStopped
)

type nodeMeta struct {
	NodeID        string `json:"node_id"`
	ServerVersion string `json:"server_version"`
	ProtocolMin   int    `json:"protocol_min"`
	ProtocolMax   int    `json:"protocol_max"`
}

type wireEnvelope struct {
	Version int              `json:"version"`
	Source  string           `json:"source"`
	Target  string           `json:"target,omitempty"`
	Message *cluster.Message `json:"message"`
}

// Transport implements cluster.Transport for more than one node.
type Transport struct {
	cfg       Config
	discovery *discoveryMaintenance
	lookupIP  func(context.Context, string) ([]net.IPAddr, error)

	mu       sync.RWMutex
	stopMu   sync.Mutex
	state    state
	handlers map[cluster.Event]cluster.Handler
	incoming chan receivedMessage
	list     *hashimemberlist.Memberlist
	// packetLimit is the largest envelope sent as one UDP packet; larger ones
	// go through reliable over TCP.
	packetLimit int
	// reliable is nil until Start.
	reliable *reliableDelivery
	cancel   context.CancelFunc
	done     chan struct{}
}

// New validates cfg and copies its keys and seeds; it opens no sockets.
func New(cfg Config) (*Transport, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	cfg.EncryptionKey = append([]byte(nil), cfg.EncryptionKey...)
	cfg.DecryptionKeys = cloneKeys(cfg.DecryptionKeys)
	cfg.SeedAddresses = append([]string(nil), cfg.SeedAddresses...)
	return &Transport{
		cfg:       cfg,
		discovery: newSystemDiscoveryMaintenance(cfg),
		lookupIP:  net.DefaultResolver.LookupIPAddr,
		state:     stateCreated,
		handlers:  make(map[cluster.Event]cluster.Handler),
		incoming:  make(chan receivedMessage, 16),
	}, nil
}

func validateConfig(cfg Config) error {
	if strings.TrimSpace(cfg.NodeID) == "" {
		return errors.New("cluster node ID is required")
	}
	if cfg.Logger == nil {
		return errors.New("cluster logger is required")
	}
	if cfg.Discovery == nil {
		return errors.New("cluster discovery store is required")
	}
	if err := validateEncryptionKeys(cfg.EncryptionKey, cfg.DecryptionKeys); err != nil {
		return err
	}
	if err := validateHostPort("bind_address", cfg.BindAddress); err != nil {
		return err
	}
	if cfg.AdvertiseAddress != "" {
		if err := validateHostPort("advertise_address", cfg.AdvertiseAddress); err != nil {
			return err
		}
	}

	if !cfg.AllowPublicBind {
		if err := rejectPublicBind(cfg.BindAddress); err != nil {
			return err
		}
	}

	if cfg.DiscoveryTTL <= 0 {
		return errors.New("discovery ttl must be positive")
	}
	if cfg.DiscoveryHeartbeat <= 0 || cfg.DiscoveryHeartbeat*2 >= cfg.DiscoveryTTL {
		return errors.New("discovery heartbeat must be greater than zero and less than half the discovery ttl")
	}
	if strings.TrimSpace(cfg.ServerVersion) == "" {
		return errors.New("server version is required")
	}

	advertisement := cfg.AdvertiseAddress
	if advertisement == "" {
		advertisement = cfg.BindAddress
	}
	probeAt := time.Unix(1, 0).UTC()
	if err := (cluster.DiscoveryNode{
		NodeID:           cfg.NodeID,
		AdvertiseAddress: advertisement,
		ServerVersion:    cfg.ServerVersion,
		ProtocolMin:      supportedProtocolMin,
		ProtocolMax:      supportedProtocolMax,
		UpdatedAt:        probeAt,
		ExpiresAt:        probeAt.Add(time.Second),
	}).Validate(); err != nil {
		return fmt.Errorf("cluster node metadata: %w", err)
	}

	if len(cfg.SeedAddresses) > maximumConfiguredSeeds {
		return fmt.Errorf("seed addresses must contain at most %d entries", maximumConfiguredSeeds)
	}

	for _, seed := range cfg.SeedAddresses {
		if err := validateHostPort("seed_address", seed); err != nil {
			return err
		}
	}

	meta, err := json.Marshal(localNodeMeta(cfg))
	if err != nil {
		return fmt.Errorf("encode local node metadata: %w", err)
	}
	if len(meta) > hashimemberlist.MetaMaxSize {
		return fmt.Errorf("local node metadata exceeds %d bytes", hashimemberlist.MetaMaxSize)
	}

	return nil
}

func validateEncryptionKeys(primary []byte, fallbacks [][]byte) error {
	if err := validateEncryptionKey(primary); err != nil {
		return err
	}
	if len(fallbacks) > maximumDecryptionKeys {
		return fmt.Errorf("cluster decryption keys must contain at most %d entries", maximumDecryptionKeys)
	}
	seen := make(map[string]struct{}, 1+len(fallbacks))
	seen[string(primary)] = struct{}{}
	for index, key := range fallbacks {
		if err := validateEncryptionKey(key); err != nil {
			return fmt.Errorf("cluster decryption key %d: %w", index, err)
		}
		if _, exists := seen[string(key)]; exists {
			return errors.New("cluster encryption keyring contains duplicate keys")
		}
		seen[string(key)] = struct{}{}
	}
	return nil
}

func validateEncryptionKey(key []byte) error {
	if len(key) != 16 && len(key) != 24 && len(key) != 32 {
		return errors.New("cluster encryption key must be 16, 24, or 32 bytes")
	}
	return nil
}

func cloneKeys(keys [][]byte) [][]byte {
	cloned := make([][]byte, len(keys))
	for index := range keys {
		cloned[index] = append([]byte(nil), keys[index]...)
	}
	return cloned
}

func localNodeMeta(cfg Config) nodeMeta {
	return nodeMeta{
		NodeID:        cfg.NodeID,
		ServerVersion: cfg.ServerVersion,
		ProtocolMin:   supportedProtocolMin,
		ProtocolMax:   supportedProtocolMax,
	}
}

func validateHostPort(field, value string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(value))
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("%s must be a host:port address", field)
	}
	return nil
}

func rejectPublicBind(bindAddress string) error {
	host, _, err := net.SplitHostPort(bindAddress)
	if err != nil {
		return err
	}
	if host == "0.0.0.0" || host == "::" || host == "[::]" {
		return errors.New("binding the cluster transport to a public interface is rejected by default")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return nil
	}
	return errors.New("binding the cluster transport to a public interface is rejected by default")
}

// NodeID returns cfg.NodeID.
func (t *Transport) NodeID() string {
	return t.cfg.NodeID
}

// AdvertiseAddress reports the endpoint memberlist chose when it started.
func (t *Transport) AdvertiseAddress() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.list == nil {
		return ""
	}
	local := t.list.LocalNode()
	return net.JoinHostPort(local.Addr.String(), strconv.Itoa(int(local.Port)))
}

// PeerCount reports how many peers this node currently sees; 0 before Start.
func (t *Transport) PeerCount() int {
	t.mu.RLock()
	list := t.list
	t.mu.RUnlock()
	if list == nil {
		return 0
	}
	return max(list.NumMembers()-1, 0)
}

// Start joins the cluster and starts the discovery loop. It is idempotent
// while running and fails if any joined peer is not admitted.
func (t *Transport) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.state {
	case stateStarted:
		return nil
	case stateStopping, stateStopped:
		return cluster.ErrStopped
	}

	config, admission, err := t.memberlistConfig(ctx)
	if err != nil {
		return err
	}

	network, err := newBoundedNetwork(config)
	if err != nil {
		return err
	}
	config.Transport = network
	list, err := hashimemberlist.Create(config)
	if err != nil {
		_ = network.Shutdown()
		return fmt.Errorf("create memberlist: %w", err)
	}

	local := list.LocalNode()
	if t.cfg.RequireNonLoopback && !local.Addr.IsGlobalUnicast() {
		_ = list.Shutdown()
		return errors.New("Memberlist cannot advertise a loopback or non-routable address; set PROCTOR_CLUSTER_ADVERTISE_ADDRESS or Cluster.Memberlist.BindAddress")
	}

	advertisement := t.cfg.AdvertiseAddress
	if advertisement == "" {
		advertisement = net.JoinHostPort(local.Addr.String(), strconv.Itoa(int(local.Port)))
	}
	t.discovery.cfg.advertiseAddress = advertisement
	seeds, err := t.discovery.prepare(ctx)
	if err != nil {
		_ = list.Shutdown()
		return err
	}
	t.joinInitialSeeds(ctx, list, seeds)
	if err := admission.finishStartup(); err != nil {
		t.discovery.rollback(ctx)
		_ = list.Shutdown()
		return err
	}
	if err := t.admitJoinedPeers(list.LocalNode(), list.Members()); err != nil {
		if t.cfg.Metrics != nil {
			t.cfg.Metrics.ObserveClusterAdmission(admissionReason(err))
		}
		t.discovery.rollback(ctx)
		_ = list.Shutdown()
		return err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	t.list = list
	t.packetLimit = config.UDPBufferSize - packetOverheadBytes
	t.reliable = newReliableDelivery(list.SendReliable)
	t.cancel = cancel
	t.done = make(chan struct{})
	t.state = stateStarted
	done := t.done
	reconciler := newSeedReconciler(list)
	go func() {
		defer close(done)
		var handlers sync.WaitGroup
		for range 4 {
			handlers.Go(func() { t.receive(runCtx) })
		}
		defer handlers.Wait()
		t.discovery.run(runCtx, func(ctx context.Context, seeds []string) error {
			return reconciler.rejoin(ctx, seeds)
		})
	}()
	return nil
}

// boundedNetwork retains Memberlist's native transport, with a write
// deadline on established outbound streams as well as a dial timeout.
type boundedNetwork struct{ *hashimemberlist.NetTransport }

func newBoundedNetwork(config *hashimemberlist.Config) (*boundedNetwork, error) {
	attempts := 1
	if config.BindPort == 0 {
		// Binding TCP and UDP to the same ephemeral port can race with a
		// different process claiming that port between the two binds.
		attempts = 10
	}
	for attempt := 1; ; attempt++ {
		network, err := hashimemberlist.NewNetTransport(&hashimemberlist.NetTransportConfig{
			BindAddrs: []string{config.BindAddr}, BindPort: config.BindPort,
			Logger: config.Logger, MetricLabels: config.MetricLabels,
		})
		if err == nil {
			if config.BindPort == 0 {
				config.BindPort = network.GetAutoBindPort()
				if config.AdvertisePort == 0 {
					config.AdvertisePort = config.BindPort
				}
			}
			return &boundedNetwork{network}, nil
		}
		// Memberlist formats the listener error with %v, so errors.Is can't
		// see EADDRINUSE and the message text is the only signal.
		if attempt == attempts || !strings.Contains(err.Error(), "address already in use") {
			return nil, fmt.Errorf("create memberlist network transport: %w", err)
		}
	}
}

func (n *boundedNetwork) DialTimeout(address string, timeout time.Duration) (net.Conn, error) {
	return n.DialAddressTimeout(hashimemberlist.Address{Addr: address}, timeout)
}

func (n *boundedNetwork) DialAddressTimeout(address hashimemberlist.Address, timeout time.Duration) (net.Conn, error) {
	conn, err := n.NetTransport.DialAddressTimeout(address, timeout)
	if err != nil {
		return nil, err
	}
	if err = conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (t *Transport) memberlistConfig(ctx context.Context) (*hashimemberlist.Config, *admissionDelegate, error) {
	bindHost, bindPort, err := net.SplitHostPort(t.cfg.BindAddress)
	if err != nil {
		return nil, nil, err
	}
	bindPortNumber, err := (&net.Resolver{}).LookupPort(ctx, "tcp", bindPort)
	if err != nil {
		return nil, nil, fmt.Errorf("bind port: %w", err)
	}

	config := hashimemberlist.DefaultLANConfig()
	// A crashed node never announces it left. Wait one discovery lease after
	// it is declared dead before its name may move to another address.
	config.DeadNodeReclaimTime = t.cfg.DiscoveryTTL
	config.Name = t.cfg.NodeID
	config.BindAddr = bindHost
	config.BindPort = bindPortNumber
	config.AdvertisePort = bindPortNumber
	if advertiseErr := t.configureAdvertiseAddress(ctx, config); advertiseErr != nil {
		return nil, nil, advertiseErr
	}
	keyring, err := hashimemberlist.NewKeyring(cloneKeys(t.cfg.DecryptionKeys), append([]byte(nil), t.cfg.EncryptionKey...))
	if err != nil {
		return nil, nil, fmt.Errorf("create memberlist keyring: %w", err)
	}
	admission := newAdmissionDelegate(t)
	config.Keyring = keyring
	config.Delegate = &delegate{transport: t}
	config.Events = &eventDelegate{transport: t}
	config.Alive = admission
	config.Merge = admission
	config.Conflict = admission
	config.DelegateProtocolVersion = uint8(wireProtocolVersion)
	config.DelegateProtocolMin = uint8(supportedProtocolMin)
	config.DelegateProtocolMax = uint8(supportedProtocolMax)
	config.Logger = newMemberlistLogger(t.cfg.Logger)
	return config, admission, nil
}

func (t *Transport) configureAdvertiseAddress(ctx context.Context, cfg *hashimemberlist.Config) error {
	if t.cfg.AdvertiseAddress == "" {
		bindIP := net.ParseIP(cfg.BindAddr)
		if bindIP.IsUnspecified() {
			address, err := detectPrivateAdvertiseAddress(bindIP.To4() == nil)
			if err != nil {
				return err
			}
			cfg.AdvertiseAddr = address.String()
		}
		return nil
	}
	host, port, err := net.SplitHostPort(t.cfg.AdvertiseAddress)
	if err != nil {
		return err
	}
	cfg.AdvertiseAddr, err = t.resolveAdvertiseHost(ctx, host)
	if err != nil {
		return err
	}
	cfg.AdvertisePort, err = (&net.Resolver{}).LookupPort(ctx, "tcp", port)
	if err != nil {
		return fmt.Errorf("advertise port: %w", err)
	}
	return nil
}

func detectPrivateAdvertiseAddress(preferIPv6 bool) (net.IP, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("detect private cluster address: %w", err)
	}
	var ipv4 net.IP
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if !ok || !network.IP.IsPrivate() {
			continue
		}
		if network.IP.To4() != nil && ipv4 == nil {
			ipv4 = network.IP
		}
		if network.IP.To4() == nil && preferIPv6 {
			return network.IP, nil
		}
	}
	if ipv4 != nil {
		return ipv4, nil
	}
	return nil, errors.New("no private cluster address found; set PROCTOR_CLUSTER_ADVERTISE_ADDRESS or Cluster.Memberlist.BindAddress")
}

// joinInitialSeeds only logs a failed join: the discovery loop keeps retrying.
func (t *Transport) joinInitialSeeds(ctx context.Context, list *hashimemberlist.Memberlist, seeds []string) {
	if len(seeds) > 0 {
		if _, err := list.Join(seeds); err != nil {
			if t.cfg.Metrics != nil {
				t.cfg.Metrics.ObserveClusterDiscovery("initial_join", "error")
			}
			t.cfg.Logger.ErrorContext(ctx, "memberlist join incomplete", err)
		} else if t.cfg.Metrics != nil {
			t.cfg.Metrics.ObserveClusterDiscovery("initial_join", "success")
		}
	} else if t.cfg.Metrics != nil {
		t.cfg.Metrics.ObserveClusterDiscovery("initial_join", "empty")
	}
}

// resolveAdvertiseHost resolves a hostname to the IP memberlist needs, while
// discovery keeps the hostname, so orchestrators can reassign container IPs.
func (t *Transport) resolveAdvertiseHost(ctx context.Context, host string) (string, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	addresses, err := t.lookupIP(ctx, host)
	if err != nil {
		return "", fmt.Errorf("resolve cluster advertise host %q: %w", host, err)
	}
	for _, address := range addresses {
		if ipv4 := address.IP.To4(); ipv4 != nil {
			return ipv4.String(), nil
		}
	}
	for _, address := range addresses {
		if ipv6 := address.IP.To16(); ipv6 != nil {
			return ipv6.String(), nil
		}
	}
	return "", fmt.Errorf("resolve cluster advertise host %q: no IP addresses returned", host)
}

// Stop leaves the cluster and withdraws the advertisement. It is idempotent and
// waits for the discovery goroutine even past ctx's deadline.
func (t *Transport) Stop(ctx context.Context) error {
	t.stopMu.Lock()
	defer t.stopMu.Unlock()

	t.mu.Lock()
	switch t.state {
	case stateStopped:
		t.mu.Unlock()
		return nil
	case stateCreated:
		t.state = stateStopped
		t.mu.Unlock()
		return nil
	case stateStarted:
		t.state = stateStopping
	}
	cancel := t.cancel
	done := t.done
	if cancel != nil {
		t.cancel = nil
	}
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		// Wait even past the caller's deadline: the goroutine may still be in a
		// DiscoveryStore call, and persistence closes after Stop returns.
		<-done
		t.mu.Lock()
		if t.done == done {
			t.done = nil
		}
		t.mu.Unlock()
	}

	t.mu.Lock()
	list, reliable := t.list, t.reliable
	t.mu.Unlock()
	if reliable != nil {
		reliable.close()
	}
	if list != nil {
		if timeout, ok := memberlistLeaveTimeout(ctx); ok {
			_ = list.Leave(timeout)
		}
		_ = list.Shutdown()
		t.mu.Lock()
		if t.list == list {
			t.list = nil
		}
		t.mu.Unlock()
	}
	if reliable != nil {
		// Queues are closed and outbound network writes have a deadline.
		// Join the workers even if the graceful leave budget has expired.
		reliable.workers.Wait()
	}
	if ctx.Err() == nil {
		t.discovery.withdraw(ctx)
	}
	t.mu.Lock()
	t.state = stateStopped
	t.done = nil
	t.cancel = nil
	t.list = nil
	t.mu.Unlock()
	return ctx.Err()
}

func memberlistLeaveTimeout(ctx context.Context) (time.Duration, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	timeout := time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return 0, false
		}
		if remaining < timeout {
			timeout = remaining
		}
	}
	return timeout, true
}

// Ping fails only once Stop has begun; an unstarted transport is healthy.
func (t *Transport) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.state == stateStopping || t.state == stateStopped {
		return cluster.ErrStopped
	}
	return nil
}

// RegisterHandler fails with cluster.ErrHandlerExists if the event already has a handler.
func (t *Transport) RegisterHandler(event cluster.Event, handler cluster.Handler) error {
	if handler == nil {
		return errors.New("cluster message handler is nil")
	}
	probe := &cluster.Message{Event: event}
	if err := probe.Validate(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state == stateStopping || t.state == stateStopped {
		return cluster.ErrStopped
	}
	if _, exists := t.handlers[event]; exists {
		return fmt.Errorf("%w: %s", cluster.ErrHandlerExists, event)
	}
	t.handlers[event] = handler
	return nil
}

// Broadcast sends to every peer, never to this node; per-peer failures are joined.
func (t *Transport) Broadcast(ctx context.Context, message *cluster.Message) error {
	if err := t.validateSend(ctx, message); err != nil {
		return err
	}
	payload, err := t.encodeEnvelope("", message)
	if err != nil {
		return err
	}
	t.mu.RLock()
	list, packetLimit := t.list, t.packetLimit
	t.mu.RUnlock()
	if list == nil {
		return cluster.ErrNotStarted
	}
	members := list.Members()
	recipients := 0
	for _, member := range members {
		if member != nil && member.Name != t.cfg.NodeID {
			recipients++
		}
	}
	if t.cfg.Metrics != nil {
		t.cfg.Metrics.ObserveClusterFanout(recipients)
	}
	return t.fanOut(ctx, list, members, payload, packetLimit, message.Event, message.Priority)
}

// fanOut sends a packet-sized envelope synchronously over UDP; a larger one is
// queued per peer and its result is only observed later.
func (t *Transport) fanOut(
	ctx context.Context,
	sender memberSender,
	members []*hashimemberlist.Node,
	payload []byte,
	packetLimit int,
	event cluster.Event,
	priority bool,
) error {
	if len(payload) > packetLimit {
		return broadcastMembers(ctx, t.cfg.NodeID, members, payload, t.queueReliable(event, priority))
	}
	return broadcastMembers(
		ctx,
		t.cfg.NodeID,
		members,
		payload,
		sender.SendBestEffort,
		func(err error) { t.observeSentMessage(event, payload, err) },
	)
}

func (t *Transport) queueReliable(event cluster.Event, priority bool) func(*hashimemberlist.Node, []byte) error {
	return func(member *hashimemberlist.Node, payload []byte) error {
		t.reliable.enqueue(member, payload, priority, func(err error) { t.observeSentMessage(event, payload, err) })
		return nil
	}
}

// memberSender is the Memberlist send surface used for peer delivery.
type memberSender interface {
	SendBestEffort(*hashimemberlist.Node, []byte) error
	SendReliable(*hashimemberlist.Node, []byte) error
}

func broadcastMembers(
	ctx context.Context,
	localNodeID string,
	members []*hashimemberlist.Node,
	payload []byte,
	send func(*hashimemberlist.Node, []byte) error,
	observers ...func(error),
) error {
	var result error
	for _, member := range members {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if member.Name == localNodeID {
			continue
		}
		err := send(member, payload)
		for _, observe := range observers {
			if observe != nil {
				observe(err)
			}
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("send to %s: %w", member.Name, err))
		}
	}
	return result
}

// SendToNode sends to one node; targeting this node runs its handler
// synchronously.
func (t *Transport) SendToNode(ctx context.Context, nodeID string, message *cluster.Message) error {
	if err := t.validateSend(ctx, message); err != nil {
		return err
	}

	if nodeID == t.cfg.NodeID {
		err := t.dispatchLocal(ctx, message.Clone())
		if t.cfg.Metrics != nil {
			result := "success"
			if err != nil {
				result = "error"
			}

			t.cfg.Metrics.ObserveClusterMessage("local", t.metricEvent(message.Event), result, len(message.Data))
		}

		return err
	}

	payload, err := t.encodeEnvelope(nodeID, message)
	if err != nil {
		return err
	}

	t.mu.RLock()
	list, packetLimit := t.list, t.packetLimit
	t.mu.RUnlock()
	if list == nil {
		return cluster.ErrNotStarted
	}

	for _, member := range list.Members() {
		meta, metaErr := decodeNodeMeta(member.Meta)
		if (metaErr != nil && member.Name == nodeID) || (metaErr == nil && (meta.NodeID == nodeID || member.Name == nodeID)) {
			return t.sendToMember(list, member, payload, packetLimit, message.Event, message.Priority)
		}
	}

	return fmt.Errorf("%w: %s", cluster.ErrNodeUnavailable, nodeID)
}

// sendToMember routes by size the same way as fanOut.
func (t *Transport) sendToMember(
	sender memberSender,
	member *hashimemberlist.Node,
	payload []byte,
	packetLimit int,
	event cluster.Event,
	priority bool,
) error {
	if len(payload) > packetLimit {
		return t.queueReliable(event, priority)(member, payload)
	}

	err := sender.SendBestEffort(member, payload)
	t.observeSentMessage(event, payload, err)
	return err
}

func (t *Transport) observeSentMessage(event cluster.Event, payload []byte, err error) {
	if t.cfg.Metrics == nil {
		return
	}
	result := "success"
	switch {
	case errors.Is(err, errReliableQueueFull):
		result = "dropped"
	case err != nil:
		result = "error"
	}
	t.cfg.Metrics.ObserveClusterMessage("send", t.metricEvent(event), result, len(payload))
}

// metricEvent labels unregistered events as "unregistered": peers choose event
// names, and only registration bounds metric cardinality.
func (t *Transport) metricEvent(event cluster.Event) string {
	t.mu.RLock()
	_, registered := t.handlers[event]
	t.mu.RUnlock()
	if !registered {
		return "unregistered"
	}
	return string(event)
}

func (t *Transport) validateSend(ctx context.Context, message *cluster.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := message.Validate(); err != nil {
		return err
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	switch t.state {
	case stateStarted:
		return nil
	case stateStopping, stateStopped:
		return cluster.ErrStopped
	default:
		return cluster.ErrNotStarted
	}
}

func (t *Transport) encodeEnvelope(target string, message *cluster.Message) ([]byte, error) {
	payload, err := json.Marshal(wireEnvelope{
		Version: wireProtocolVersion,
		Source:  t.cfg.NodeID,
		Target:  target,
		Message: message.Clone(),
	})
	if err != nil {
		return nil, fmt.Errorf("encode cluster wire message: %w", err)
	}
	if len(payload) > maxWireBytes {
		return nil, fmt.Errorf("cluster wire message exceeds %d bytes", maxWireBytes)
	}
	return payload, nil
}

func (t *Transport) dispatchLocal(ctx context.Context, message *cluster.Message) error {
	t.mu.RLock()
	handler := t.handlers[message.Event]
	t.mu.RUnlock()
	if handler == nil {
		return nil
	}
	if err := callHandler(ctx, handler, message); err != nil {
		t.cfg.Logger.ErrorContext(
			ctx,
			fmt.Sprintf("cluster message handler failed event=%s data_bytes=%d", message.Event, len(message.Data)),
			err,
		)
		return fmt.Errorf("handle cluster event %s: %w", message.Event, err)
	}
	return nil
}

func callHandler(ctx context.Context, handler cluster.Handler, message *cluster.Message) (resultErr error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			resultErr = errors.New("cluster message handler panicked")
		}
	}()
	return handler(ctx, message)
}

func decodeNodeMeta(raw []byte) (nodeMeta, error) {
	var meta nodeMeta
	if len(raw) == 0 {
		return meta, errors.New("empty node metadata")
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, err
	}
	if strings.TrimSpace(meta.NodeID) == "" {
		return meta, errors.New("node metadata missing node_id")
	}
	return meta, nil
}

// DecodeEncryptionKey decodes standard base64 and requires 16, 24 or 32 bytes.
func DecodeEncryptionKey(encoded string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("decode cluster encryption key: %w", err)
	}
	if len(key) != 16 && len(key) != 24 && len(key) != 32 {
		return nil, errors.New("cluster encryption key must decode to 16, 24, or 32 bytes")
	}
	return key, nil
}

// DecodeEncryptionKeyring also rejects duplicate keys and too many fallbacks.
func DecodeEncryptionKeyring(primary string, fallbacks []string) ([]byte, [][]byte, error) {
	primaryKey, err := DecodeEncryptionKey(primary)
	if err != nil {
		return nil, nil, err
	}
	decodedFallbacks := make([][]byte, 0, len(fallbacks))
	for index, encoded := range fallbacks {
		key, decodeErr := DecodeEncryptionKey(encoded)
		if decodeErr != nil {
			return nil, nil, fmt.Errorf("decode cluster decryption key %d: %w", index, decodeErr)
		}
		decodedFallbacks = append(decodedFallbacks, key)
	}
	if err := validateEncryptionKeys(primaryKey, decodedFallbacks); err != nil {
		return nil, nil, err
	}
	return primaryKey, decodedFallbacks, nil
}

var _ cluster.Transport = (*Transport)(nil)
