package main

import (
	"context"
	"crypto"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/fxamacker/cbor/v2"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"tailscale.com/wgengine/filter"
	"time"

	"github.com/cretz/bine/tor"
)

const verbose bool = true
const prefix string = "oc"

type Addr string

type ConnInfo struct {
	ServerPublic Addr
	Version      int
}

func (ci ConnInfo) Addr() Addr {
	x, err := cbor.Marshal(ci)
	if err != nil {
		panic(err)
	}

	if verbose {
		log.Printf("onioncat address: %q", x)
		log.Printf("onioncat address: %x", x)
	}
	return Addr(prefix + base64.RawURLEncoding.EncodeToString(x))
}

func ParseAddr(addr Addr) (*ConnInfo, error) {
	rest, ok := strings.CutPrefix(string(addr), "oc")
	if !ok {
		return nil, errors.New("onioncat address does not start with \"" + prefix + "\"")
	}

	x, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return nil, fmt.Errorf("base64 decode: %w", err)
	}

	w := new(ConnInfo)
	if err := cbor.Unmarshal(x, w); err != nil {
		return nil, fmt.Errorf("CBOR unmarshal: %v", err)
	}

	return w, nil
}

// ConnPacketConn is a connected datagram socket. Read and Write preserve UDP
// datagram boundaries, while the net.PacketConn methods are available to code
// that prefers packet-oriented APIs. LocalAddr and RemoteAddr identify the
// destination and source endpoints of an incoming server flow.
type ConnPacketConn interface {
	net.Conn
	net.PacketConn
}

// listener is a net.Listener accepting incoming connections or UDP flows on
// one port of the server's own tailcat address. See [Server.Listen].
type listener struct {
	s    *Server
	udp  bool
	port uint16

	conns   chan net.Conn // handed from netstack flow handlers to Accept
	closedc chan struct{} // closed when the listener is closed

	closed bool // guarded by s.listenerMu
}

func main() {
	ctx := context.Background()

	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	fmt.Println("")

	t, err := tor.Start(ctx, &tor.StartConf{DataDir: "/Users/emiliomendoza/programming/projects/onioncat/datadir"})
	if err != nil {
		return err
	}
	defer t.Close()

	// server
	listenctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	onion, err := t.Listen(listenctx, &tor.ListenConf{Version3: true, RemotePorts: []int{9999}})
	if err != nil {
		return err
	}

	fmt.Println(onion.ID + ".onion") // this is your "address"
	conn, err := onion.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()

	_, err = io.Copy(os.Stdout, conn)
	return err

}
