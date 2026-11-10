package main

import (
	"crypto"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"tailscale.com/wgengine/filter"
)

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
	AllowClient func(k crypto.PrivateKey) bool

	// startMu serializes Start and the implicit start in Listen.
	startMu sync.Mutex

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

func (s *Server) stack() NetStack {
	if s.Stack != nil {
		return s.Stack
	}
	return kernelNetStack{}
}

func (s *Server) idle() time.Duration {
	if s.UDPIdleTimeout == 0 {
		s.UDPIdleTimeout = DefaultUDPIdleTimeout
		return s.UDPIdleTimeout
	}
	return s.UDPIdleTimeout
}

// listenerForPort returns the active listener for the given network ("tcp" or
// "udp") and port on the server's own address, or nil if there is none.
func (s *Server) listenerForPort(network string, port uint16) *listener {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	if network == "udp" {
		return s.udpListeners[port]
	}
	return s.tcpListeners[port]
}

func (s *Server) addr(port uint16) string {
	return net.JoinHostPort(s.Host, strconv.Itoa(int(port)))
}

func (s *Server) ServeTCP(port uint16) error {
	ln, err := s.stack().Listen("tcp", s.addr(port))
	if err != nil {
		return err
	}
	s.ServeListener(ln, port)
	return nil
}

func (s *Server) ServeUDP(port uint16) error {
	pc, err := s.stack().ListenPacket("udp", s.addr(port))
	if err != nil {
		return err
	}
	s.ServePacketConn(pc, port)
	return nil
}

// ServeListener serves an existing listener as if it were the given port.
// It wraps [Server.OnTCP] and sends the requests to it.
func (s *Server) ServeListener(ln net.Listener, port uint16) {
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if h := s.OnTCP(port); h != nil {
				go h(c)
			} else {
				c.Close()
			}
		}
	}()
}

func (s *Server) ServePacketConn(pc net.PacketConn, port uint16) {
	s.idle()

	go func() {
		var mu sync.Mutex
	}()
}
