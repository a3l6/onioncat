package onioncat

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"

	"net"
	"net/netip"
	"sync"
	"time"

	"git.emilio-mendoza.com/emiliomendoza/onioncat/onioncat/netstack"
	"github.com/cretz/bine/tor"
	"tailscale.com/types/nettype"
	"tailscale.com/wgengine/filter"
)

const linkport = 1
const pskLen = 32

// TODO: Review this
const addrWithPsk = 1
const addrNoPsk = 2

const maxPendingAuth = 64

// netstack addrs
var serverAddr = netip.MustParseAddr("100.64.0.1")
var clientAddr = netip.MustParseAddr("100.64.0.2")

type ConnPacketConn = nettype.ConnPacketConn

// NetStack is anything handing out listeners, like the kernel, userspace stack like
// gVisor, etc.
type NetStack interface {
	Listen(network string, address string) (net.Listener, error)
	ListenPacket(network string, address string) (net.PacketConn, error)
}

type kernelNetStack struct{}

func (kernelNetStack) Listen(netw string, addr string) (net.Listener, error) {
	return net.Listen(netw, addr)
}

func (kernelNetStack) ListenPacket(netw string, addr string) (net.PacketConn, error) {
	return net.ListenPacket(netw, addr)
}

type Server struct {
	Stack NetStack
	Host  string
	// Key is the server's node identity.
	// If zero, Start generates a new ephemeral key.
	Key crypto.PrivateKey

	// TODO: take tailscales docs for these
	PresharedKey        []byte
	DisablePresharedKey bool

	// DataDir is where Tor keeps its state. Empty means a temporary dir, which
	// will make every start slower as Tor re-bootstraps.
	DataDir string

	// AllowClient, if non-nil, reports whether the client with node
	// key k may connect. It is consulted when a client that is not
	// already connected announces itself. A client it rejects is
	// silently ignored and is asked about again if it retries, which
	// clients do about once a second while trying to connect. If nil,
	// all clients are allowed.
	//
	// It is called without any server lock held and may block, for
	// example on a lookup in another service, and may call other
	// Server methods. A slow answer delays only that client, and at
	// most one call per key is in flight at a time. Because a rejected
	// client keeps retrying, an expensive hook should remember its
	// negative answers itself.
	//
	// AllowClient decides admission only; it is not asked again about
	// a connected client. Use [Server.DisconnectClient] to drop one.
	// For a fixed or hand-maintained list of keys, use a [KeySet]:
	//
	//	var allow tailcat.KeySet
	//	allow.Add(k)
	//	s.AllowClient = allow.Contains
	//
	// It must be set before calling Start.
	AllowClient func(k ed25519.PublicKey) bool

	// startMu serializes Start and the implicit start in Listen.
	startMu sync.Mutex

	tor     *tor.Tor
	onion   *tor.OnionService
	psk     []byte // nil when disabled
	authSem chan struct{}
	logf    func(format string, args ...any)

	linkLn net.Listener
	Logf   func(format string, args ...any)

	linksMu sync.Mutex
	links   map[net.Conn]struct{} // open client links, so Close can end them
	closed  bool

	// listenerMu guards the listener maps below and serializes packet
	// filter rebuilds as the listener set changes.
	listenerMu   sync.Mutex
	tcpListeners map[uint16]*listener // keyed by port on the server's own address
	udpListeners map[uint16]*listener // keyed by port on the server's own address

	// AllowProxy, if non-nil, reports whether
	// a TCP or UDP proxy is allowed for that target.
	AllowProxy func(netip.AddrPort) bool

	// OnTCP, if non-nil, specifies a func that returns a handler to handle
	// incoming connections to the provided port. If nil or if it returns nil,
	// then a RST is sent.
	//
	// This only applies to connections directly to the server node and not
	// when being a subnet router. See OnTCPForward for relayed connections.
	// Connections to a port with an active [Server.Listen] listener go to
	// that listener and are never offered to OnTCP.
	//
	// It must be set before calling Start.
	OnTCP func(port uint16) (handler func(net.Conn))

	// OnTCPForward, if non-nil, specifies a func that returns a handler to handle
	// incoming connections to the provided IP:port. If nil or if it returns nil,
	// then a RST is sent.
	//
	// This only applies to connections relayed through the server and not to the server
	// itself. See OnTCP for direct connections to the server.
	//
	// It must be set before calling Start. Setting it also widens the
	// packet filter installed at Start to admit traffic to any
	// destination, not just the server's own address.
	OnTCPForward func(netip.AddrPort) (handler func(net.Conn))

	// OnUDP, if non-nil, specifies a func that returns a handler for an
	// incoming UDP flow to the provided port. Each handler receives a connected
	// packet connection for one client source IP:port. Datagram boundaries are
	// preserved, and LocalAddr and RemoteAddr report the destination and source
	// of the flow. If nil or if it returns nil, the flow is dropped.
	//
	// This only applies to packets addressed directly to the server node and not
	// when being a subnet router. See OnUDPForward for relayed packets.
	// Flows to a port with an active [Server.Listen] listener go to that
	// listener and are never offered to OnUDP.
	//
	// It must be set before calling Start.
	OnUDP func(port uint16) (handler func(ConnPacketConn))

	// OnUDPForward is like OnUDP for UDP flows addressed through the server to
	// another IP:port. Setting it also widens the packet filter installed at
	// Start to admit UDP traffic to any destination.
	//
	// It must be set before calling Start.
	OnUDPForward func(netip.AddrPort) (handler func(ConnPacketConn))

	// ServedTCPPorts, if non-nil, restricts which TCP ports on the
	// server's own address the packet filter admits new inbound
	// connections to. If nil, connections to all ports reach OnTCP,
	// which remains the per-port gate either way. Callers that know
	// their served ports statically (like the tailcat CLI) can set
	// this for defense in depth. Ports with an active [Server.Listen]
	// listener are always admitted, whether or not listed here.
	//
	// Unlike OnTCP's nil-handler response, packets dropped by the
	// filter get no RST; a client dialing a filtered port times out.
	//
	// It must be set before calling Start.
	ServedTCPPorts []filter.PortRange

	// ServedUDPPorts, if non-nil, restricts which UDP ports on the server's own
	// address the packet filter admits. If nil, packets to all ports reach
	// OnUDP, which remains the per-flow gate either way. Ports with an
	// active [Server.Listen] listener are always admitted, whether or
	// not listed here.
	//
	// It must be set before calling Start.
	ServedUDPPorts []filter.PortRange

	// UDPIdleTimeout is how long an inactive incoming UDP flow remains open.
	// A zero value uses [DefaultUDPIdleTimeout]. Successful reads and writes
	// reset the timeout. It must be set before calling Start.
	UDPIdleTimeout time.Duration
}

const DefaultUDPIdleTimeout time.Duration = 2 * time.Minute

// Start connects to the DERP relay and begins accepting clients,
// first picking defaults for any unset configuration fields: a new
// ephemeral key, log.Printf for logging, and the nearest region of
// the default DERP map.
//
// It returns an error if the server was already started, including
// implicitly by [Server.Listen].
func (s *Server) Start() error {
	return s.StartContext(context.Background())
}

// StartContext is Start with a context bounding relay discovery and startup.
// Cancelling ctx after startup does not stop the server; use Close instead.
func (s *Server) StartContext(ctx context.Context) error {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	return s.startLocked(ctx)
}

func (s *Server) startLocked(ctx context.Context) error {
	if s.tor != nil {
		return errors.New("onioncat: Server.Start called twice")
	}

	if s.UDPIdleTimeout < 0 {
		return errors.New("onioncat: Server.UDPIdleTimeout must not be negative")
	}

	logf := s.Logf
	if logf == nil {
		logf = log.Printf
	}

	var psk []byte
	switch {
	case s.DisablePresharedKey:
	case len(s.PresharedKey) == 0:
		psk = make([]byte, pskLen)
		if _, err := rand.Read(psk); err != nil {
			return err
		}
	case len(s.PresharedKey) == pskLen:
		psk = s.PresharedKey
	default:
		return fmt.Errorf("torcat: Server.Preshared key must be %d bytes, got %d bytes", pskLen, len(s.PresharedKey))
	}

	if psk == nil && s.AllowClient == nil {
		logf("onioncat: WARN: no pre-shared key and now AllowClient, anyone with address can connect")
	}

	t, err := tor.Start(ctx, &tor.StartConf{
		DataDir: s.DataDir,
	})
	if err != nil {
		return fmt.Errorf("tor.Start: %w", err)
	}

	if err := t.EnableNetwork(ctx, true); err != nil {
		t.Close()
		return fmt.Errorf("tor bootstrap: %w", err)
	}

	onion, err := t.Listen(ctx, &tor.ListenConf{
		RemotePorts: []int{linkport},
		Version3:    true,
		Key:         s.Key,
	})
	if err != nil {
		t.Close()
		return fmt.Errorf("onioncat: publishing onion service: %w", err)
	}

	s.tor = t
	s.onion = onion
	s.psk = psk
	s.logf = logf
	s.links = make(map[net.Conn]struct{})
	s.authSem = make(chan struct{}, maxPendingAuth)
	go s.acceptLinks()

	return nil
}

func (s *Server) Addr() netip.Addr { return serverAddr }

// OnionKey returns the onion service's private key, for saving and passing
// back to [Server.Key] to keep the same address across restarts
func (s *Server) OnionAddr() string {
	s.startMu.Lock()
	defer s.startMu.Unlock()

	if s.onion == nil {
		return ""
	}

	return encodeAddr(s.psk, s.onion.ID)
}

func (s *Server) acceptLinks() {
	for {
		link, err := s.onion.Accept()
		if err != nil {
			return
		}

		go s.serveLink(link)
	}
}

func (s *Server) serveLink(link net.Conn) {
	select {
	case s.authSem <- struct{}{}:
	default:
		link.Close() // too many handshakes
		return
	}

	clientKey, err := serverHandshake(link, s.onion.ID, s.psk, s.AllowClient)
	<-s.authSem
	if err != nil {
		link.Close()
		return
	}

	who := base64.RawURLEncoding.EncodeToString(clientKey)[:8]

	if !s.trackLink(link) {
		link.Close()
		return
	}

	defer s.untrackLink(link)

	ns, err := netstack.Create(s.logf, link)
	if err != nil {
		link.Close()
		return
	}

	defer ns.Close()

	ns.SetLocalIPs(serverAddr)

	ns.ProcessLocalIPs = true
	ns.ProcessSubnets = true

	ns.GetTCPHandlerForFlow = func(src, dst netip.AddrPort) (handler func(net.Conn), intercept bool) {

		// TODO: go over serverAddr
		if dst.Addr() == serverAddr {
			if ln := s.listenerForPort("tcp", dst.Port()); ln != nil {
				return ln.handle, true
			}

			if s.OnTCP == nil {
				return nil, true // send RST
			}

			return s.OnTCP(dst.Port()), true
		}

		if s.OnTCPForward == nil {
			return nil, true // send RST
		}
		return s.OnTCPForward(dst), true
	}

	ns.GetUDPHandlerForFlow = func(src netip.AddrPort, dst netip.AddrPort) (handler func(ConnPacketConn), intercept bool) {
		var h func(ConnPacketConn)
		if dst.Addr() == serverAddr {
			if ln := s.listenerForPort("udp", dst.Port()); ln != nil {
				h = func(c ConnPacketConn) { ln.handle(c) }
			} else if s.OnUDP != nil {
				h = s.OnUDP(dst.Port())
			}
		} else if s.OnUDPForward != nil {
			h = s.OnUDPForward(dst)
		}

		if h == nil {
			return nil, true
		}

		return func(c ConnPacketConn) { h(newIdlePacketConn(c, s.udpIdleTimeout())) }, true
	}

	if err := ns.Start(nil); err != nil {
		return
	}

	s.logf("onioncat: client %s connected", who)
	err = ns.Wait()
	s.logf("onioncat: client %s disconnected: %v", who, err)
}

func (s *Server) trackLink(link net.Conn) bool {
	s.linksMu.Lock()
	defer s.linksMu.Unlock()

	if s.closed {
		return false
	}

	s.links[link] = struct{}{}
	return true
}

func (s *Server) untrackLink(link net.Conn) {
	s.linksMu.Lock()
	defer s.linksMu.Unlock()
	delete(s.links, link)
}

func (s *Server) Close() error {
	s.startMu.Lock()
	defer s.startMu.Unlock()

	if s.tor == nil {
		return nil
	}

	s.onion.Close()

	s.linksMu.Lock()
	s.closed = true
	for link := range s.links {
		link.Close()
	}
	s.linksMu.Unlock()

	s.listenerMu.Lock()
	for _, ln := range s.tcpListeners {
		ln.closeLocked(false)
	}

	for _, ln := range s.udpListeners {
		ln.closeLocked(false)
	}

	s.listenerMu.Unlock()

	return s.tor.Close()
}

func encodeAddr(psk []byte, onionID string) string {
	var buf []byte
	if psk != nil {
		buf = append(buf, addrWithPsk)
		buf = append(buf, psk...)
	} else {
		buf = append(buf, addrNoPsk)
	}

	buf = append(buf, []byte(onionID)...)

	return "oc" + base64.RawURLEncoding.EncodeToString(buf)
}

func ParseAddr(addr string) (psk []byte, onionID string, err error) {
	if len(addr) < 2 || addr[:2] != "oc" {
		return nil, "", errors.New("onioncat: address must start with \"" + prefix + "\"")
	}

	buf, err := base64.RawURLEncoding.DecodeString(addr[2:])
	if err != nil || len(buf) < 2 {
		return nil, "", errors.New("onioncat: malformed address")
	}

	switch buf[0] {
	case addrWithPsk:
		if len(buf) <= 1+pskLen {
			return nil, "", errors.New("onioncat: malformed address")
		}
		return buf[1 : 1+pskLen], string(buf[1+pskLen:]), nil
	case addrNoPsk:
		return nil, string(buf[1:]), nil
	}
	return nil, "", fmt.Errorf("onioncat: unknown address version %d", buf[0])
}

func (s *Server) udpIdleTimeout() time.Duration {
	if s.UDPIdleTimeout == 0 {
		s.UDPIdleTimeout = DefaultUDPIdleTimeout
		return s.UDPIdleTimeout
	}
	return s.UDPIdleTimeout
}

type idlePacketConn struct {
	ConnPacketConn
	idle time.Duration
}

func newIdlePacketConn(c ConnPacketConn, idle time.Duration) ConnPacketConn {
	return &idlePacketConn{ConnPacketConn: c, idle: idle}
}

func (c *idlePacketConn) touch()                      { c.SetReadDeadline(time.Now().Add(c.idle)) }
func (c *idlePacketConn) Read(p []byte) (int, error)  { c.touch(); return c.ConnPacketConn.Read(p) }
func (c *idlePacketConn) Write(p []byte) (int, error) { c.touch(); return c.ConnPacketConn.Write(p) }
func (c *idlePacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	c.touch()
	return c.ConnPacketConn.ReadFrom(p)
}
func (c *idlePacketConn) WriteTo(p []byte, a net.Addr) (int, error) {
	c.touch()
	return c.ConnPacketConn.WriteTo(p, a)
}
