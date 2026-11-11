package onioncat

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sync"

	"git.emilio-mendoza.com/emiliomendoza/onioncat/onioncat/netstack"
	"github.com/cretz/bine/tor"
)

// Client connects to a [Server] over a Tor onion service stream.
// Populate Server (the only required field, or use the [NewClient]
// shorthand), then just dial: [Client.Dial], the DialTCP methods, and the
// DialUDP methods lazily start Tor and establish the link on first use,
// picking defaults for any unset fields.
type Client struct {
	// Server is the onioncat address identifying the server to connect to.
	// It is required and must be set before the client's first use.
	Server Addr

	// Key is the client's identity, which servers can allowlist.
	// If nil, a new ephemeral key is generated at first use.
	// If set, it must be set before the client's first use.
	Key ed25519.PrivateKey

	// Logf is the logger used for debug messages. If nil, log.Printf
	// is used. If set, it must be set before the client's first use.
	Logf func(format string, args ...any)

	startMu sync.Mutex         // guards the fields below and the one-time startup work
	key     ed25519.PrivateKey // the effective identity; Key or generated
	tor     *tor.Tor
	ns      *netstack.Impl // non-nil once started
}

// keyLocked returns the client's effective private key, resolving it
// from the Key field (or generating a fresh one) on first use.
// c.startMu must be held.
func (c *Client) keyLocked() (ed25519.PrivateKey, error) {
	if c.key == nil {
		if c.Key != nil {
			c.key = c.Key
		} else {
			_, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return nil, err
			}
			c.key = priv
		}
	}
	return c.key, nil
}

// NewClient returns a client that will connect to the server
// identified by the given onioncat address. It is shorthand for
// &Client{Server: server}; see [Client] for the optional fields that
// may also be set before the client's first use.
func NewClient(server Addr) *Client {
	return &Client{Server: server}
}

// PublicKey returns the client's public key, generating the key first
// if the Key field is nil and the client hasn't yet been used.
func (c *Client) PublicKey() (ed25519.PublicKey, error) {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	priv, err := c.keyLocked()
	if err != nil {
		return nil, err
	}
	return priv.Public().(ed25519.PublicKey), nil
}

// Close shuts down the client, closing the link to the server and Tor.
func (c *Client) Close() error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.ns != nil {
		c.ns.Close()
		c.ns = nil
	}
	if c.tor == nil {
		return nil // never used
	}
	err := c.tor.Close()
	c.tor = nil
	return err
}

// up brings up the client on first use: it starts Tor, opens a stream
// to the server's onion service, authenticates, and runs a netstack
// over that stream. ctx bounds all of it. Failed attempts are retried
// on the next call.
func (c *Client) up(ctx context.Context) (*netstack.Impl, error) {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.ns != nil {
		return c.ns, nil
	}
	logf := c.Logf
	if logf == nil {
		logf = log.Printf
	}
	psk, onionID, err := ParseAddr(string(c.Server))
	if err != nil {
		return nil, err
	}
	priv, err := c.keyLocked()
	if err != nil {
		return nil, err
	}

	if c.tor == nil {
		t, err := tor.Start(ctx, &tor.StartConf{})
		if err != nil {
			return nil, fmt.Errorf("tor.Start: %w", err)
		}
		c.tor = t
	}
	// Dialer also enables the network and waits for Tor to bootstrap.
	dialer, err := c.tor.Dialer(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("tor bootstrap: %w", err)
	}
	link, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(onionID+".onion", fmt.Sprint(linkport)))
	if err != nil {
		return nil, fmt.Errorf("onioncat: dialing onion service: %w", err)
	}
	if err := clientHandshake(link, onionID, psk, priv); err != nil {
		link.Close()
		return nil, err
	}

	ns, err := netstack.Create(logf, link)
	if err != nil {
		link.Close()
		return nil, err
	}
	ns.SetLocalIPs(clientAddr)
	// Don't accept any incoming connections or flows to the client.
	ns.GetTCPHandlerForFlow = func(src, dst netip.AddrPort) (handler func(net.Conn), intercept bool) {
		return nil, true
	}
	ns.GetUDPHandlerForFlow = func(src, dst netip.AddrPort) (handler func(ConnPacketConn), intercept bool) {
		return nil, true
	}
	if err := ns.Start(nil); err != nil {
		ns.Close()
		return nil, err
	}
	c.ns = ns
	return ns, nil
}

// Dial opens a connection to the given network/address through the server.
// The network must be "tcp" or "udp" and the address an IP:port; an empty
// host (":8080") means the server itself.
//
// On a Client's first use (any Dial method), the client lazily starts
// Tor, connects to the server's onion service, and authenticates.
func (c *Client) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("onioncat: Dial: %w", err)
	}
	ip := serverAddr
	if host != "" {
		if ip, err = netip.ParseAddr(host); err != nil {
			return nil, fmt.Errorf("onioncat: Dial: host %q is not an IP address", host)
		}
	}
	port, err := net.LookupPort(network, portStr)
	if err != nil {
		return nil, fmt.Errorf("onioncat: Dial: %w", err)
	}
	ap := netip.AddrPortFrom(ip, uint16(port))
	switch network {
	case "tcp":
		return c.DialTCP(ctx, ap)
	case "udp":
		return c.DialUDP(ctx, ap)
	}
	return nil, fmt.Errorf("onioncat: Dial: unsupported network %q", network)
}

// DialTCPPort opens a TCP connection to the given port on the server.
// See [Client.Dial] for the lazy startup behavior.
func (c *Client) DialTCPPort(ctx context.Context, port uint16) (net.Conn, error) {
	return c.DialTCP(ctx, netip.AddrPortFrom(serverAddr, port))
}

// DialTCP opens a TCP connection to an arbitrary IP:port through the server,
// which must be configured to forward it (see [Server.OnTCPForward]).
// See [Client.Dial] for the lazy startup behavior.
func (c *Client) DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	ns, err := c.up(ctx)
	if err != nil {
		return nil, err
	}
	if !ap.IsValid() {
		return nil, errors.New("onioncat: DialTCP: invalid address")
	}
	return ns.DialContextTCP(ctx, ap)
}

// DialUDPPort opens a connected UDP packet connection to the given port on the
// server. Each Write sends one datagram and each Read receives one datagram.
// See [Client.Dial] for the lazy startup behavior.
func (c *Client) DialUDPPort(ctx context.Context, port uint16) (ConnPacketConn, error) {
	return c.DialUDP(ctx, netip.AddrPortFrom(serverAddr, port))
}

// DialUDP opens a connected UDP packet connection to an arbitrary IP:port
// through the server, which must be configured to forward UDP (see
// [Server.OnUDPForward]).
// See [Client.Dial] for the lazy startup behavior.
func (c *Client) DialUDP(ctx context.Context, ap netip.AddrPort) (ConnPacketConn, error) {
	ns, err := c.up(ctx)
	if err != nil {
		return nil, err
	}
	if !ap.IsValid() {
		return nil, errors.New("onioncat: DialUDP: invalid address")
	}
	// The client only has an IPv4 address, so IPv6 targets get no bind.
	if !ap.Addr().Is4() {
		return ns.DialContextUDP(ctx, ap)
	}
	return ns.DialContextUDPWithBind(ctx, clientAddr, ap)
}
