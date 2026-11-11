// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause
//
// Portions of this file are derived from tailscale.com/wgengine/netstack.

// Package netstack runs gVisor's userspace TCP/IP stack over a byte stream.
//
// IP packets are exchanged with the peer as frames: a 2-byte big-endian
// length followed by the packet. Create one Impl per stream.
package netstack

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
	"tailscale.com/types/nettype"
)

const nicID = 1

const (
	linkQueueLen = 512 // outbound packets queued before the stack drops
	defaultMTU   = 1280

	maxInFlightConnectionAttempts = 1024

	// Kept small: the link is slow and large buffers only add latency.
	tcpRXBufMinSize = tcp.MinBufferSize
	tcpRXBufDefSize = tcp.DefaultReceiveBufferSize
	tcpRXBufMaxSize = 1 << 20
	tcpTXBufMinSize = tcp.MinBufferSize
	tcpTXBufDefSize = tcp.DefaultSendBufferSize
	tcpTXBufMaxSize = 1 << 20

	maxUDPPacketSize = 65535
)

// LocalBackend is unused. Pass nil to Start.
type LocalBackend = any

// Impl contains the state for the netstack implementation.
type Impl struct {
	// GetTCPHandlerForFlow conditionally handles an incoming TCP flow for the
	// provided (src/port, dst/port) 4-tuple.
	//
	// A nil value is equivalent to a func returning (nil, false).
	//
	// If func returns intercept=false, the default forwarding behavior (if
	// ProcessLocalIPs and/or ProcessSubnets) takes place.
	//
	// When intercept=true, the behavior depends on whether the returned
	// handler is non-nil: if nil, the connection is rejected. If non-nil,
	// handler takes over the TCP conn.
	GetTCPHandlerForFlow func(src, dst netip.AddrPort) (handler func(net.Conn), intercept bool)

	// GetUDPHandlerForFlow is the UDP equivalent. The conn has no idle
	// timeout; the handler is responsible for closing it.
	GetUDPHandlerForFlow func(src, dst netip.AddrPort) (handler func(nettype.ConnPacketConn), intercept bool)

	// ProcessLocalIPs is whether un-intercepted flows to this node's own
	// addresses are forwarded to the same port on 127.0.0.1.
	// It can only be set before calling Start.
	ProcessLocalIPs bool

	// ProcessSubnets is whether un-intercepted flows to any other address
	// are dialed out from this machine. If false, such flows are refused.
	// It can only be set before calling Start.
	ProcessSubnets bool

	ipstack   *stack.Stack
	linkEP    *channel.Endpoint
	link      io.ReadWriteCloser
	logf      func(format string, args ...any)
	ctx       context.Context    // alive until Close or link failure
	ctxCancel context.CancelFunc // called on Close or link failure
	injectWG  sync.WaitGroup     // wait for the inject goroutines
	ready     atomic.Bool        // set to true once Start has been called

	stopOnce sync.Once
	stopErr  error // why the pumps stopped; read after ctx is done

	// atomicIsLocalIPFunc reports whether an IP is one of this node's own
	// addresses. It's always a non-nil func. Changed by SetLocalIPs.
	atomicIsLocalIPFunc atomic.Value // of func(netip.Addr) bool

	// forwardDialFunc, if non-nil, replaces net.Dialer.DialContext for
	// outgoing TCP when forwarding. Useful in tests.
	forwardDialFunc func(ctx context.Context, network, address string) (net.Conn, error)

	mu       sync.Mutex
	localIPs map[netip.Addr]bool
}

func setTCPBufSizes(ipstack *stack.Stack) error {
	tcpRXBufOpt := tcpip.TCPReceiveBufferSizeRangeOption{
		Min:     tcpRXBufMinSize,
		Default: tcpRXBufDefSize,
		Max:     tcpRXBufMaxSize,
	}
	if tcpipErr := ipstack.SetTransportProtocolOption(tcp.ProtocolNumber, &tcpRXBufOpt); tcpipErr != nil {
		return fmt.Errorf("could not set TCP RX buf size: %v", tcpipErr)
	}
	tcpTXBufOpt := tcpip.TCPSendBufferSizeRangeOption{
		Min:     tcpTXBufMinSize,
		Default: tcpTXBufDefSize,
		Max:     tcpTXBufMaxSize,
	}
	if tcpipErr := ipstack.SetTransportProtocolOption(tcp.ProtocolNumber, &tcpTXBufOpt); tcpipErr != nil {
		return fmt.Errorf("could not set TCP TX buf size: %v", tcpipErr)
	}
	return nil
}

// Create creates and populates a new Impl that exchanges IP packets over
// link. Each packet travels as a 2-byte big-endian length followed by the raw
// packet. The Impl takes ownership of link and closes it.
func Create(logf func(format string, args ...any), link io.ReadWriteCloser) (*Impl, error) {
	if logf == nil {
		return nil, errors.New("nil logger")
	}
	if link == nil {
		return nil, errors.New("nil link")
	}
	ns := &Impl{
		logf:     logf,
		link:     link,
		localIPs: make(map[netip.Addr]bool),
	}
	ns.ctx, ns.ctxCancel = context.WithCancel(context.Background())
	ns.atomicIsLocalIPFunc.Store(func(netip.Addr) bool { return false })

	ns.ipstack = stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4, icmp.NewProtocol6},
	})

	// Requires a gVisor with the fix for google/gvisor#11632.
	cubicOpt := tcpip.CongestionControlOption("cubic")
	if tcpipErr := ns.ipstack.SetTransportProtocolOption(tcp.ProtocolNumber, &cubicOpt); tcpipErr != nil {
		return nil, fmt.Errorf("could not set cubic congestion control: %v", tcpipErr)
	}
	// RACK only helps on paths that reorder, which a stream never does, and
	// it recovers badly from burst loss (tailscale/tailscale#21946).
	recovery := tcpip.TCPRecovery(0)
	if tcpipErr := ns.ipstack.SetTransportProtocolOption(tcp.ProtocolNumber, &recovery); tcpipErr != nil {
		return nil, fmt.Errorf("could not set TCP loss recovery: %v", tcpipErr)
	}
	if err := setTCPBufSizes(ns.ipstack); err != nil {
		return nil, err
	}

	ns.linkEP = channel.New(linkQueueLen, defaultMTU, "")
	if tcpipProblem := ns.ipstack.CreateNIC(nicID, ns.linkEP); tcpipProblem != nil {
		return nil, fmt.Errorf("could not create netstack NIC: %v", tcpipProblem)
	}
	// Accept packets for, and reply from, addresses not registered on the NIC.
	ns.ipstack.SetPromiscuousMode(nicID, true)
	ns.ipstack.SetSpoofing(nicID, true)
	ns.ipstack.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
		{Destination: header.IPv6EmptySubnet, NIC: nicID},
	})
	return ns, nil
}

// Start installs the flow handlers and starts moving packets.
func (ns *Impl) Start(LocalBackend) error {
	tcpFwd := tcp.NewForwarder(ns.ipstack, tcpRXBufDefSize, maxInFlightConnectionAttempts, ns.acceptTCP)
	udpFwd := udp.NewForwarder(ns.ipstack, ns.acceptUDPNoICMP)
	ns.ipstack.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)
	ns.ipstack.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)
	if ns.ready.Swap(true) {
		panic("already started")
	}
	ns.injectWG.Add(2)
	go func() { defer ns.injectWG.Done(); ns.stop(ns.injectInbound()) }()
	go func() { defer ns.injectWG.Done(); ns.stop(ns.injectOutbound()) }()
	return nil
}

// stop records why the pumps ended and unblocks everything waiting on them.
func (ns *Impl) stop(err error) {
	ns.stopOnce.Do(func() {
		ns.stopErr = err
		ns.ctxCancel()
		ns.link.Close() // unblocks the other pump
	})
}

// Wait blocks until the link fails or Close is called, and returns the cause.
func (ns *Impl) Wait() error {
	<-ns.ctx.Done()
	ns.injectWG.Wait()
	return ns.stopErr
}

func (ns *Impl) Close() error {
	ns.stop(net.ErrClosed)
	// Close linkEP before aborting endpoints that can generate replies.
	ns.linkEP.Close()
	ns.ipstack.Close()
	ns.ipstack.Wait()
	ns.injectWG.Wait()
	return nil
}

// SetTransportProtocolOption forwards to the underlying stack.
func (ns *Impl) SetTransportProtocolOption(transport tcpip.TransportProtocolNumber, option tcpip.SettableTransportProtocolOption) tcpip.Error {
	return ns.ipstack.SetTransportProtocolOption(transport, option)
}

// SetLocalIPs replaces the set of addresses that count as this node's own.
// It may be called before or after Start.
func (ns *Impl) SetLocalIPs(addrs ...netip.Addr) {
	newIPs := make(map[netip.Addr]bool, len(addrs))
	for _, ip := range addrs {
		newIPs[ip.Unmap()] = true
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	for ip := range ns.localIPs {
		if !newIPs[ip] {
			if err := ns.ipstack.RemoveAddress(nicID, tcpip.AddrFromSlice(ip.AsSlice())); err != nil {
				ns.logf("netstack: could not deregister IP %s: %v", ip, err)
			}
		}
	}
	for ip := range newIPs {
		if ns.localIPs[ip] {
			continue
		}
		pa := tcpip.ProtocolAddress{
			Protocol:          ipv4.ProtocolNumber,
			AddressWithPrefix: tcpip.AddrFromSlice(ip.AsSlice()).WithPrefix(),
		}
		if ip.Is6() {
			pa.Protocol = ipv6.ProtocolNumber
		}
		if err := ns.ipstack.AddProtocolAddress(nicID, pa, stack.AddressProperties{}); err != nil {
			ns.logf("netstack: could not register IP %s: %v", ip, err)
		}
	}
	ns.localIPs = newIPs
	ns.atomicIsLocalIPFunc.Store(func(ip netip.Addr) bool { return newIPs[ip] })
}

// isLocalIP reports whether ip is one of this node's own addresses.
func (ns *Impl) isLocalIP(ip netip.Addr) bool {
	return ns.atomicIsLocalIPFunc.Load().(func(netip.Addr) bool)(ip)
}

// injectInbound reads framed packets from the link into the stack.
func (ns *Impl) injectInbound() error {
	var hdr [2]byte
	for {
		if _, err := io.ReadFull(ns.link, hdr[:]); err != nil {
			return err
		}
		pkt := make([]byte, binary.BigEndian.Uint16(hdr[:]))
		if _, err := io.ReadFull(ns.link, pkt); err != nil {
			return err
		}
		if len(pkt) == 0 {
			continue
		}
		pb := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(pkt)})
		switch header.IPVersion(pkt) {
		case header.IPv4Version:
			ns.linkEP.InjectInbound(header.IPv4ProtocolNumber, pb)
		case header.IPv6Version:
			ns.linkEP.InjectInbound(header.IPv6ProtocolNumber, pb)
		}
		pb.DecRef()
	}
}

// injectOutbound writes the stack's outgoing packets to the link.
func (ns *Impl) injectOutbound() error {
	frame := make([]byte, 2, 2+defaultMTU)
	for {
		pkt := ns.linkEP.ReadContext(ns.ctx)
		if pkt == nil {
			return ns.ctx.Err()
		}
		view := pkt.ToView()
		frame = append(frame[:2], view.AsSlice()...)
		view.Release()
		pkt.DecRef()
		binary.BigEndian.PutUint16(frame, uint16(len(frame)-2))
		// One Write per frame keeps header and packet together.
		if _, err := ns.link.Write(frame); err != nil {
			return err
		}
	}
}

func (ns *Impl) DialContextTCP(ctx context.Context, ipp netip.AddrPort) (*gonet.TCPConn, error) {
	remoteAddress := tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(ipp.Addr().AsSlice()),
		Port: ipp.Port(),
	}
	return gonet.DialContextTCP(ctx, ns.ipstack, remoteAddress, ipTypeOf(ipp.Addr()))
}

// DialContextTCPWithBind creates a new gonet.TCPConn connected to the specified
// remoteAddress with its local address bound to localAddr on an available port.
func (ns *Impl) DialContextTCPWithBind(ctx context.Context, localAddr netip.Addr, remoteAddr netip.AddrPort) (*gonet.TCPConn, error) {
	remoteAddress := tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(remoteAddr.Addr().AsSlice()),
		Port: remoteAddr.Port(),
	}
	localAddress := tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(localAddr.AsSlice()),
	}
	return gonet.DialTCPWithBind(ctx, ns.ipstack, localAddress, remoteAddress, ipTypeOf(remoteAddr.Addr()))
}

func (ns *Impl) DialContextUDP(ctx context.Context, ipp netip.AddrPort) (*gonet.UDPConn, error) {
	remoteAddress := &tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(ipp.Addr().AsSlice()),
		Port: ipp.Port(),
	}
	return gonet.DialUDP(ns.ipstack, nil, remoteAddress, ipTypeOf(ipp.Addr()))
}

// DialContextUDPWithBind creates a new gonet.UDPConn. Connected to remoteAddr.
// With its local address bound to localAddr on an available port.
func (ns *Impl) DialContextUDPWithBind(ctx context.Context, localAddr netip.Addr, remoteAddr netip.AddrPort) (*gonet.UDPConn, error) {
	remoteAddress := &tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(remoteAddr.Addr().AsSlice()),
		Port: remoteAddr.Port(),
	}
	localAddress := &tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(localAddr.AsSlice()),
	}
	return gonet.DialUDP(ns.ipstack, localAddress, remoteAddress, ipTypeOf(remoteAddr.Addr()))
}

// ListenPacket listens for incoming packets for the given network and address.
// Address must be of the form "ip:port" or "[ip]:port". Only udp4 and udp6
// are supported.
func (ns *Impl) ListenPacket(network, address string) (net.PacketConn, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("netstack: ParseAddrPort(%q): %w", address, err)
	}
	var networkProto tcpip.NetworkProtocolNumber
	switch network {
	case "udp4":
		networkProto = ipv4.ProtocolNumber
		if !ap.Addr().Is4() {
			return nil, fmt.Errorf("netstack: udp4 requires an IPv4 address")
		}
	case "udp6":
		networkProto = ipv6.ProtocolNumber
		if !ap.Addr().Is6() {
			return nil, fmt.Errorf("netstack: udp6 requires an IPv6 address")
		}
	default:
		return nil, fmt.Errorf("netstack: unsupported network %q", network)
	}
	var wq waiter.Queue
	ep, nserr := ns.ipstack.NewEndpoint(udp.ProtocolNumber, networkProto, &wq)
	if nserr != nil {
		return nil, fmt.Errorf("netstack: NewEndpoint: %v", nserr)
	}
	localAddress := tcpip.FullAddress{
		NIC:  nicID,
		Addr: tcpip.AddrFromSlice(ap.Addr().AsSlice()),
		Port: ap.Port(),
	}
	if err := ep.Bind(localAddress); err != nil {
		ep.Close()
		return nil, fmt.Errorf("netstack: Bind(%v): %v", localAddress, err)
	}
	return gonet.NewUDPConn(&wq, ep), nil
}

// ListenTCP listens for TCP connections on the given address. A listener
// takes precedence over GetTCPHandlerForFlow for its address and port.
func (ns *Impl) ListenTCP(network, address string) (*gonet.TCPListener, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("netstack: ParseAddrPort(%q): %w", address, err)
	}
	var networkProto tcpip.NetworkProtocolNumber
	switch network {
	case "tcp4":
		networkProto = ipv4.ProtocolNumber
		if ap.Addr().IsValid() && !ap.Addr().Is4() {
			return nil, fmt.Errorf("netstack: tcp4 requires an IPv4 address")
		}
	case "tcp6":
		networkProto = ipv6.ProtocolNumber
		if ap.Addr().IsValid() && !ap.Addr().Is6() {
			return nil, fmt.Errorf("netstack: tcp6 requires an IPv6 address")
		}
	default:
		return nil, fmt.Errorf("netstack: unsupported network %q", network)
	}
	localAddress := tcpip.FullAddress{
		NIC:  nicID,
		Port: ap.Port(),
	}
	if ap.Addr().IsValid() && !ap.Addr().IsUnspecified() {
		localAddress.Addr = tcpip.AddrFromSlice(ap.Addr().AsSlice())
	}
	return gonet.ListenTCP(ns.ipstack, localAddress, networkProto)
}

var (
	ipv4Loopback = netip.MustParseAddr("127.0.0.1")
	ipv6Loopback = netip.MustParseAddr("::1")
)

func (ns *Impl) acceptTCP(r *tcp.ForwarderRequest) {
	reqDetails := r.ID()
	clientRemoteIP := netaddrIPFromNetstackIP(reqDetails.RemoteAddress)
	if !clientRemoteIP.IsValid() {
		ns.logf("invalid RemoteAddress in TCP ForwarderRequest: %s", stringifyTEI(reqDetails))
		r.Complete(true) // sends a RST
		return
	}
	clientRemoteAddrPort := netip.AddrPortFrom(clientRemoteIP, reqDetails.RemotePort)

	dialIP := netaddrIPFromNetstackIP(reqDetails.LocalAddress)
	isLocal := ns.isLocalIP(dialIP)
	dstAddrPort := netip.AddrPortFrom(dialIP, reqDetails.LocalPort)

	var wq waiter.Queue

	// We can't create the endpoint or complete the inbound request until
	// we're sure the connection can be handled. This sets up the TCP
	// connection and should be called immediately before it is handled.
	getConnOrReset := func(opts ...tcpip.SettableSocketOption) *gonet.TCPConn {
		ep, err := r.CreateEndpoint(&wq)
		if err != nil {
			ns.logf("CreateEndpoint error for %s: %v", stringifyTEI(reqDetails), err)
			r.Complete(true) // sends a RST
			return nil
		}
		r.Complete(false)
		for _, opt := range opts {
			ep.SetSockOpt(opt)
		}
		// Let connections to vanished peers time out eventually.
		ep.SocketOptions().SetKeepAlive(true)
		return gonet.NewTCPConn(&wq, ep)
	}

	if ns.GetTCPHandlerForFlow != nil {
		handler, ok := ns.GetTCPHandlerForFlow(clientRemoteAddrPort, dstAddrPort)
		if ok {
			if handler == nil {
				r.Complete(true)
				return
			}
			c := getConnOrReset() // will send a RST if it fails
			if c == nil {
				return
			}
			handler(c)
			return
		}
	}

	switch {
	case isLocal && ns.ProcessLocalIPs:
		dialIP = ipv4Loopback
	case !isLocal && ns.ProcessSubnets:
		// dial the requested address as is
	default:
		r.Complete(true) // sends a RST
		return
	}
	dialAddr := netip.AddrPortFrom(dialIP, reqDetails.LocalPort)

	if !ns.forwardTCP(getConnOrReset, &wq, dialAddr) {
		r.Complete(true) // sends a RST
	}
}

func (ns *Impl) forwardTCP(getClient func(...tcpip.SettableSocketOption) *gonet.TCPConn, wq *waiter.Queue, dialAddr netip.AddrPort) (handled bool) {
	dialAddrStr := dialAddr.String()

	ctx, cancel := context.WithCancel(ns.ctx)
	defer cancel()

	// Cancel the outbound dial if the client hangs up while we wait.
	waitEntry, notifyCh := waiter.NewChannelEntry(waiter.EventHUp)
	wq.EventRegister(&waitEntry)
	defer wq.EventUnregister(&waitEntry)
	done := make(chan bool)
	defer close(done)
	go func() {
		select {
		case <-notifyCh:
		case <-done:
		}
		cancel()
	}()

	// Attempt to dial the outbound connection before we accept the inbound one.
	dialFunc := ns.forwardDialFunc
	if dialFunc == nil {
		var stdDialer net.Dialer
		dialFunc = stdDialer.DialContext
	}
	backend, err := dialFunc(ctx, "tcp", dialAddrStr)
	if err != nil {
		ns.logf("netstack: could not connect to backend server at %s: %v", dialAddrStr, err)
		return
	}
	defer backend.Close()

	// From here either getClient succeeds, or it answers the client with a
	// RST itself. Either way the caller no longer needs to clean up.
	handled = true

	// We dialed the connection; we can complete the client's TCP handshake.
	client := getClient()
	if client == nil {
		return
	}
	defer client.Close()

	backendHalfCloser, backendIsHalfCloser := backend.(interface{ CloseWrite() error })
	connClosed := make(chan error, 2)
	// Each direction half-closes its destination once the source is done,
	// so the destination's peer sees EOF while the other direction keeps
	// flowing.
	go func() {
		_, err := io.Copy(backend, client)
		connClosed <- err
		if backendIsHalfCloser {
			backendHalfCloser.CloseWrite()
		}
	}()
	go func() {
		_, err := io.Copy(client, backend)
		connClosed <- err
		client.CloseWrite()
	}()
	// Wait for both ends of the connection to close.
	for range 2 {
		<-connClosed
	}
	return
}

// acceptUDPNoICMP wraps acceptUDP to satisfy udp.ForwarderHandler. Returning
// true drops unserviced packets silently instead of sending ICMP errors.
func (ns *Impl) acceptUDPNoICMP(r *udp.ForwarderRequest) bool {
	ns.acceptUDP(r)
	return true
}

func (ns *Impl) acceptUDP(r *udp.ForwarderRequest) {
	sess := r.ID()
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		ns.logf("acceptUDP: could not create endpoint: %v", err)
		return
	}
	dstAddr, ok := ipPortOfNetstackAddr(sess.LocalAddress, sess.LocalPort)
	if !ok {
		ep.Close()
		return
	}
	srcAddr, ok := ipPortOfNetstackAddr(sess.RemoteAddress, sess.RemotePort)
	if !ok {
		ep.Close()
		return
	}

	if get := ns.GetUDPHandlerForFlow; get != nil {
		h, intercept := get(srcAddr, dstAddr)
		if intercept {
			if h == nil {
				ep.Close()
				return
			}
			go h(gonet.NewUDPConn(&wq, ep))
			return
		}
	}

	isLocal := ns.isLocalIP(dstAddr.Addr())
	if (isLocal && !ns.ProcessLocalIPs) || (!isLocal && !ns.ProcessSubnets) {
		ep.Close()
		return
	}
	c := gonet.NewUDPConn(&wq, ep)
	go ns.forwardUDP(c, srcAddr, dstAddr)
}

// forwardUDP proxies between client (with addr clientAddr) and dstAddr.
//
// dstAddr may be either a local IP, in which case we proxy to 127.0.0.1, or
// any other IP, in which case we proxy to it directly.
func (ns *Impl) forwardUDP(client *gonet.UDPConn, clientAddr, dstAddr netip.AddrPort) {
	port, srcPort := dstAddr.Port(), clientAddr.Port()

	var backendListenAddr *net.UDPAddr
	var backendRemoteAddr *net.UDPAddr
	if ns.isLocalIP(dstAddr.Addr()) {
		backendRemoteAddr = &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: int(port)}
		backendListenAddr = &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: int(srcPort)}
	} else {
		backendRemoteAddr = net.UDPAddrFromAddrPort(dstAddr)
		if dstAddr.Addr().Is4() {
			backendListenAddr = &net.UDPAddr{IP: net.ParseIP("0.0.0.0"), Port: int(srcPort)}
		} else {
			backendListenAddr = &net.UDPAddr{IP: net.ParseIP("::"), Port: int(srcPort)}
		}
	}

	// Try to keep the client's source port, then fall back to a random one.
	backendConn, err := net.ListenUDP("udp", backendListenAddr)
	if err != nil {
		backendListenAddr.Port = 0
		backendConn, err = net.ListenUDP("udp", backendListenAddr)
		if err != nil {
			ns.logf("netstack: could not create UDP socket, preventing forwarding to %v: %v", dstAddr, err)
			client.Close()
			return
		}
	}

	ctx, cancel := context.WithCancel(ns.ctx)

	idleTimeout := 2 * time.Minute
	if port == 53 {
		// Make DNS packet copies time out much sooner.
		idleTimeout = 30 * time.Second
	}
	timer := time.AfterFunc(idleTimeout, func() {
		cancel()
		client.Close()
		backendConn.Close()
	})
	extend := func() {
		timer.Reset(idleTimeout)
	}
	// If the whole Impl shuts down first, release the sockets right away.
	go func() {
		<-ctx.Done()
		timer.Stop()
		client.Close()
		backendConn.Close()
	}()
	startPacketCopy(ctx, cancel, client, net.UDPAddrFromAddrPort(clientAddr), backendConn, ns.logf, extend)
	startPacketCopy(ctx, cancel, backendConn, backendRemoteAddr, client, ns.logf, extend)
}

func startPacketCopy(ctx context.Context, cancel context.CancelFunc, dst net.PacketConn, dstAddr net.Addr, src net.PacketConn, logf func(string, ...any), extend func()) {
	go func() {
		defer cancel() // tear down the other direction's copy
		pkt := make([]byte, maxUDPPacketSize)
		for {
			n, srcAddr, err := src.ReadFrom(pkt)
			if err != nil {
				if ctx.Err() == nil {
					logf("read packet from %s failed: %v", srcAddr, err)
				}
				return
			}
			if _, err = dst.WriteTo(pkt[:n], dstAddr); err != nil {
				if ctx.Err() == nil {
					logf("write packet to %s failed: %v", dstAddr, err)
				}
				return
			}
			extend()
		}
	}()
}

func ipTypeOf(ip netip.Addr) tcpip.NetworkProtocolNumber {
	if ip.Is4() {
		return ipv4.ProtocolNumber
	}
	return ipv6.ProtocolNumber
}

func netaddrIPFromNetstackIP(s tcpip.Address) netip.Addr {
	switch s.Len() {
	case 4:
		return netip.AddrFrom4(s.As4())
	case 16:
		return netip.AddrFrom16(s.As16()).Unmap()
	}
	return netip.Addr{}
}

func ipPortOfNetstackAddr(a tcpip.Address, port uint16) (ipp netip.AddrPort, ok bool) {
	if addr, ok := netip.AddrFromSlice(a.AsSlice()); ok {
		return netip.AddrPortFrom(addr.Unmap(), port), true
	}
	return netip.AddrPort{}, false
}

func stringifyTEI(tei stack.TransportEndpointID) string {
	localHostPort := net.JoinHostPort(tei.LocalAddress.String(), strconv.Itoa(int(tei.LocalPort)))
	remoteHostPort := net.JoinHostPort(tei.RemoteAddress.String(), strconv.Itoa(int(tei.RemotePort)))
	return fmt.Sprintf("%s -> %s", remoteHostPort, localHostPort)
}
