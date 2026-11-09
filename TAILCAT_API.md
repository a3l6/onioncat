# Tailcat public API reference

Source: `../tailcat` (`github.com/tailscale/tailcat`, HEAD `e00cdde6f`).

Tailcat is a netcat-style tool over Tailscale's data plane (WireGuard +
DERP relays + NAT traversal) with **no** Tailscale control plane. A server
prints a **tailcat address** (`<tc-addr>`, e.g. `tcomFwWCC...`). That address
holds the server's public key, pre-shared key, and DERP region, so treat it
as a secret. The client uses it to connect. Anywhere a `<tc-addr>` is
accepted, you can also give a DNS name whose `tailcat=` TXT record contains
one.

Tailcat has two public surfaces:

1. The **`tailcat` CLI** (`cmd/tailcat`), documented in sections 1–2.
2. The **Go library** `github.com/tailscale/tailcat`, documented in section 3.

(A C shared-library wrapper also exists in `cmd/libtailcat`, see its
`tailcat.h`. It is not covered here.)

---

## 1. Global flags

These are accepted by the root command and inherited by every subcommand.
Put them before the subcommand, e.g. `tailcat --verbose ping <tc-addr>`.

| Flag | Type | Default | Description |
|---|---|---|---|
| `--serve` | string | `""` | Comma-separated ports, port ranges, or service names to serve (same syntax as `serve` args). Empty means accept one connection on any port, write it to stdout, and exit. |
| `--key` | string | `""` | `new` = ephemeral key. Empty = use saved `default` (server) / `client-default` (client) key if it exists, else ephemeral. Otherwise a path to `*.private.json` or a key name under `$CONFIG/tailcat/keys/`. |
| `--verbose` | bool | `false` | Verbose logging. |
| `--json` | bool | `false` | Server mode: print `{"listenAddr": ...}` JSON to stdout. With `perf`: print results as JSON. |
| `--derpmap-url` | string | `$TAILCAT_DERPMAP_URL` or `https://tailcat.dev/derpmap.json` | URL of the JSON DERP map used to resolve or auto-select a relay region. |

**Environment variables**

| Variable | Description |
|---|---|
| `TAILCAT_ADDR_FILE` | Server mode: write the tailcat address to this file path, or send it to a TCP address if the value has a `tcp:` prefix. |
| `TAILCAT_DERPMAP_URL` | Default for `--derpmap-url`. |
| `TAILCAT_PEER_KEY`, `TAILCAT_REMOTE_ADDR` | *Set by* the server for `exec` / `no-auth-ssh` / forced-command children: the peer's node key and its tailcat IP:port. |
| `SSH_ORIGINAL_COMMAND` | *Set by* the server for an SSH forced command (`serve ssh -- cmd`): the command the client asked for. |

---

## 2. CLI commands

General shape: `tailcat [global flags] [<subcommand> [flags]] [args...]`.
Subcommand flags must come **before** positional args.

| Command | Usage | What it does | Flags (type, default) | Example |
|---|---|---|---|---|
| *(root, server mode)* | `tailcat [--serve=<spec>] [-- <cmd> ...]` | With no args, acts like `tailcat serve`: prints a tailcat address, accepts **one** connection, copies it to stdout, then exits. | Global flags only. | `tailcat` |
| *(root, client mode)* | `tailcat <tc-addr> [<port>]` | Connects stdin/stdout to the server (port 1 by default, or the given port). Netcat-style pipe. | Global flags only. | `echo hello \| tailcat <tc-addr>` |
| `serve` | `tailcat serve [flags] [<port,service,...> ...] [-- <cmd> [args...]]` | Runs a server and prints its tailcat address. Args can be ports (`22`), ranges (`8000-8999`), mappings (`8080:80`, `5555:10.2.200.213:5555`), or services: `all`, `exit-node`, `ssh`, `no-auth-ssh`, `files`, `exec`, `perf`. Mapped ports are proxied to localhost or to the mapped target. A `-- cmd` implies `exec` (inetd-style). If `ssh` or `no-auth-ssh` is also given, the command instead becomes the SSH ForceCommand. | `--allow` string `""` (comma-separated client pubkeys, or `none`; empty = allow all)<br>`--full-address` bool `false` (embed DERP info in the address so clients don't fetch a DERP map)<br>`--files` string `""` (dir for the `files` service, with optional `:ro` (default), `:rw`, `:wo`, or `:wo+` suffix; implies `files`)<br>`--ssh-authorized-keys` string `""` (comma-separated authorized_keys paths, literal keys, or `user@github`)<br>`--psk` bool `true` (include a WireGuard pre-shared key in the address) | `tailcat serve 22,80,8000-8999`<br>`tailcat serve --ssh-authorized-keys=alice@github ssh`<br>`tailcat serve exec -- /usr/bin/fortune` |
| `recv` | `tailcat recv [flags] [<dir>]` | Receives files. Serves `<dir>` (default `.`) as a write-only SFTP drop box, shorthand for `serve --files=<dir>:wo files`. Each upload gets a unique server-chosen name. | All `serve` flags except `--files`, plus:<br>`--accept-dirs` bool `false` (accept directory trees, i.e. `:wo+`; less private) | `tailcat recv ~/inbox` |
| `ping` | `tailcat ping [--until-direct] [--timeout=10s] <tc-addr>` | Pings a server and reports whether each pong came via a DERP relay or a direct path. Useful to check NAT traversal. | `--until-direct` bool `false` (keep pinging until a direct path works; non-zero exit on timeout)<br>`--timeout` duration `10s` | `tailcat ping --until-direct <tc-addr>` |
| `perf` | `tailcat perf [flags] <tc-addr>` | iperf-like throughput and latency test against a `serve perf` server (TCP/UDP port 5201). Refuses to run through a DERP relay unless `--via-derp` is set, and never runs through Tailscale's shared relays. | `--udp` bool `false`<br>`--reverse` bool `false` (server sends)<br>`--bidir` bool `false`<br>`--time` duration `10s`<br>`--bytes` string `""` (e.g. `1G`; overrides `--time`)<br>`--parallel` int `1`<br>`--length` int `0` (bytes per write/datagram; 0 = auto)<br>`--bitrate` string `""` (e.g. `50M`; empty = max for TCP, `1M` for UDP)<br>`--interval` duration `1s` (0 disables progress)<br>`--timeout` duration `10s` (wait for direct path)<br>`--via-derp` bool `false` | `tailcat perf --udp --bitrate=50M <tc-addr>` |
| `socks` | `tailcat socks [--listen=<addr:port>] [<tc-addr>] [<cmd> [args...]]` | Runs a SOCKS5 proxy. A destination hostname that is itself a tailcat address is dialed directly. `server.tailcat` means the `<tc-addr>` argument. Any other host is reached through `<tc-addr>` as an exit node. With `<cmd>`, the proxy runs that command with `all_proxy` set. | `--listen` string `127.0.0.1:0` (bare port = localhost; bare addr = OS-assigned port) | `tailcat socks <tc-addr> curl http://server.tailcat:8081/` |
| `ssh` | `tailcat ssh [-p <port\|ip:port>] [user@]<tc-addr> [<command> [args...]]` | Execs the system `ssh` with a ProxyCommand that tunnels through tailcat. For DNS-named targets, it first checks whether a stranger could log in, and refuses if so. | `-p` string `22` (server port, or `ip:port` reached via an exit-node server)<br>`--skip-dns-safety-check` bool `false` | `tailcat ssh root@<tc-addr> uptime` |
| `cp` | `tailcat cp [-r] [-p] <source>... <target>` | Copies files to/from a server using the system `scp`. Remote paths are written `<tc-addr>:path`, and all of them must name the same server. Works with `serve files`, `recv`, or SSH servers. | `-r` bool `false` (recursive)<br>`-p` bool `false` (preserve mtimes/modes)<br>`-P` string `22` (server's SSH/file-service port) | `tailcat cp foo.txt <tc-addr>:`<br>`tailcat cp -r <tc-addr>:dir ./dir` |
| `ls` | `tailcat ls [-l] <tc-addr>[:path]` | Lists files on a `files`/SSH server using built-in SFTP, with no external binaries. | `-l` bool `false` (long listing) | `tailcat ls -l <tc-addr>:photos` |
| `forward` | `tailcat forward [flags] <tc-addr> <mapping> [<mapping> ...]` | Listens on local TCP ports and forwards connections to the server. A mapping is `port`, `local:remote`, or `local:remote-ip:remote-port` (the last one needs an exit-node server). Local port `0` = OS-chosen. | `--bind` string `127.0.0.1`<br>`--open-browser` bool `false` (needs exactly one mapping) | `tailcat forward <tc-addr> 13306:192.168.1.10:3306` |
| `browse` | `tailcat browse <tc-addr>` | Opens a browser to the server's port 80. Alias for `forward --open-browser <tc-addr> 0:80`. | none | `tailcat browse <tc-addr>` |
| `parse` | `tailcat parse <tc-addr>` | Decodes a tailcat address and prints its fields as JSON. | none | `tailcat parse <tc-addr>` |
| `resolve` | `tailcat resolve <tc-addr>` | Expands a short address (region ID) into a self-contained one with the DERP server info embedded. | none | `tailcat resolve <tc-addr>` |
| `genkey` | `tailcat genkey --key=<name> [--client] [--force] [--list] [--delete]` | Generates, lists, or deletes saved keys in `$CONFIG/tailcat/keys/`. A server key prints its tailcat address. `--client` prints a pubkey to use in `--allow`. The names `default` and `client-default` are loaded automatically. | `--key` string `""` (required for generate/delete)<br>`--client` bool `false`<br>`--force` bool `false`<br>`--delete` bool `false`<br>`--list` bool `false`<br>`--region` string `auto` (ID/code/substring, DERP hostnames, or `list`)<br>`--fixed-region` bool `false` (bake the nearest region into the key)<br>`--embed-derp-map` bool `false` (implies `--fixed-region`)<br>`--psk` bool `true` | `tailcat genkey --key=default --fixed-region`<br>`tailcat genkey --client --key=client-default` |
| `printpub` | `tailcat printpub` | Prints the public key of the client key that would be used (honors `--key`). | Global only. | `tailcat printpub` |
| `version` | `tailcat version` | Prints the version. | none | `tailcat version` |
| `readme` | `tailcat readme` | Prints the bundled README. | none | `tailcat readme` |

---


## 3. Go library (`github.com/tailscale/tailcat`)

This section describes what each type and method does, plus enough of the
underlying mechanics (section 3.1) to rebuild the library from scratch.

### 3.1 How it works (overview for reimplementation)

**Moving parts**

| Layer | Role in tailcat | What tailcat uses |
|---|---|---|
| Node key (Curve25519) | Identity of each side. The server's public key is the unguessable core of the address. | `key.NodePrivate` / `key.NodePublic` |
| WireGuard | Encrypts the tunnel. A pre-shared key (PSK) from the address is mixed into the handshake. | `wireguard-go` via Tailscale's `wgengine` |
| DERP relay | Rendezvous point and relay of last resort. Both sides connect to the **same region**, and packets are addressed by node public key. | `tailscale.com/derp` client |
| magicsock + disco | NAT traversal. Disco pings over DERP or UDP find a direct path and upgrade to it. | `magicsock`, with a **disco key derived from the node key** |
| Userspace TCP/IP stack | Every TCP/UDP socket runs inside the process. The OS routing tables and TUN devices are never touched. | gVisor `netstack` |
| Packet filter | Decides which inbound ports or forward targets are admitted. | `wgengine/filter` |

**Addressing**

- Every node gets one IPv6 address made from the Tailscale ULA prefix
  `fd7a:115c:a1e0::/48` followed by the **first 10 bytes of its node public
  key**. A peer's IP can therefore always be derived from its key, with no
  control plane involved.
- The tunnel carries only IPv6. To reach an IPv4 target through an exit
  node, the client maps it into NAT64 `64:ff9b::/96`.

**Tailcat address format (`Addr`)**

`"tc" + base64url_nopad(CBOR(wireConnInfo))`. The CBOR uses single-character
field names:

| Struct | Field → CBOR key |
|---|---|
| `wireConnInfo` | `ServerPublic`→`p` (raw 32 bytes), `ServerDiscoPublic`→`k`, `PresharedKey`→`q` (32 bytes), `Region`→`r` (list), `RegionID`→`i` |
| `wireRegion` | `RegionID`→`i`, `RegionCode`→`c`, `RegionName`→`m`, `Nodes`→`N` |
| `wireNode` | `Name`→`n`, `RegionID`→`i`, `HostName`→`h`, `CertName`→`t`, `IPv4`→`4`, `IPv6`→`6`, `STUNPort`→`s`, `DERPPort`→`d`, `InsecureForTests`→`x` |

There are two address forms:
- **Short:** only `RegionID`. The client fetches the DERP map to find the
  relay hosts.
- **Full:** an embedded `Region` with up to 2 nodes, so no fetch is needed.

The encoder drops redundant fields (region and node IDs, codes, names that
duplicate `HostName`), and `ParseAddr` restores them.

**Key derivation**

`discoPriv = HMAC-SHA256(key = nodePriv.raw32, msg = "github.com/tailscale/tailcat disco key v1")`,
clamped like a Curve25519 scalar (`b[0]&=248; b[31]&=127; b[31]|=64`). As a
result, one saved node key also fixes the disco key and the IP.

**"Meow" handshake (client registration over DERP)**

There's no control plane, so the server learns about a client from a raw
DERP packet. The packet is **not** disco-framed:

| Packet | Bytes | Direction |
|---|---|---|
| meow ping | `"meow"` + `0x01` + clientNodePub(32) + clientDiscoPub(32) | client → server |
| meowed (ack) | `"meow"` + `0x02` | server → client |

Connection flow:
1. The **server** picks a DERP region (latency probe or fixed), connects to
   it, and publishes its address.
2. The **client** parses the address, expands the region if needed, connects
   to the same DERP region, and sends meow pings about once a second until
   it gets an ack (10s timeout).
3. On a meow ping, the server calls `AllowClient(clientPub)`. If the client
   is allowed, the server adds it as a WireGuard peer (AllowedIPs = the
   client's derived `/128`, plus the PSK), registers its disco key with
   magicsock, and replies meowed. A rejected client is silently ignored and
   keeps retrying.
4. The client already knows the server's keys and PSK from the address, so
   it configures the server as its own peer. Its AllowedIPs are the server's
   `/128` plus all of IPv6, so exit-node traffic is routed too.
5. WireGuard handshakes over DERP. magicsock disco then tries to find a
   direct UDP path and switches to it when one works.
6. TCP/UDP flows run over the netstack. On the server they are dispatched in
   this order: `Listen` listeners, then `OnTCP`/`OnUDP` (traffic to the
   server's own IP), then `OnTCPForward`/`OnUDPForward` (any other
   destination, i.e. exit-node/proxy mode, gated by `AllowProxy`). The
   packet filter is built from `ServedTCPPorts`/`ServedUDPPorts`, the active
   listener ports, and whether forwarding is enabled.

**DERP map fetching**

`GET DERPMapURL` (default `https://tailcat.dev/derpmap.json`). A header hints
whether the caller is a server or a client. Cache rules:
- A cached copy younger than 1h is used without a request.
- An older copy is revalidated with `If-None-Match`.
- On failure, a stale copy is used as the fallback.

Region auto-select (`RegionID == -1`) runs netcheck latency probes and picks
the fastest region.

**The in-process TCP stack has a consequence**

Exiting right after `Close` can lose the final FIN or ACK, which is why
`DrainTCP` exists on both sides. A reimplementation with a userspace stack
needs the same thing.

### 3.2 Types and functions at a glance

| Symbol | Kind | What it is and why it exists |
|---|---|---|
| `Addr` | `string` type | The string a server gives out and a client needs in order to connect, like `tcomFwWC…`. It carries everything needed to reach and authenticate the server: the server's public key, its disco key, the pre-shared key, and which DERP relay to meet at. Since it contains the PSK, anyone holding it can connect, so treat it like a password. Format: `"tc"` + base64url(CBOR). It has one method, `Resolve`, which embeds the relay details so the address works without fetching a DERP map. `ConnBlob` is an old name for the same type. |
| `ConnInfo` | struct | The decoded, editable form of an `Addr`. Fields: `ServerPublic` (the WireGuard key the client must handshake with), `ServerDiscoPublic` (the key used for NAT-traversal pings), `PresharedKey`, and either `Region` (full relay hostnames/IPs/ports embedded) or `RegionID` (just a number to look up in the DERP map; `-1` means pick the lowest-latency one at startup). Use `ParseAddr` to go from `Addr` to `ConnInfo` and `.Addr()` to go back. Clients parse an address into it before connecting; servers build one to produce their address. |
| `Server` | struct | The listening side of a tunnel. On start it creates an identity (or uses yours), connects to a DERP relay, and waits for clients to announce themselves. It runs an in-process WireGuard peer and a userspace TCP/IP stack, so it never touches the OS network config and needs no root. Admitted clients' traffic arrives as ordinary `net.Conn`s, delivered three ways: a `Listen` listener on a port, the `OnTCP`/`OnUDP` callbacks for the server's own ports, or `OnTCPForward`/`OnUDPForward` when it relays to other hosts as an exit node. It also has ready-made handlers for SSH/SFTP (`SSHConnHandler`) and inetd-style commands (`ExecConnHandler`). The zero value is usable: `s := &Server{}; s.Start(); s.TailcatAddr()`. Details in 3.4. |
| `Client` | struct | The connecting side. You give it the server's `Addr`; it does nothing until the first `Dial`/`Ping`. Then it parses the address, finds the relay (fetching the DERP map if the address didn't embed it), connects to that relay, and sends "meow" registration packets until the server admits it. After that it brings up WireGuard to the server and tries to upgrade from the relay to a direct UDP path. Each `Dial*` call returns a normal `net.Conn` (TCP) or `ConnPacketConn` (UDP). The target is a server port, or any IP:port behind a server running as an exit node. One `Client` means one tunnel to one server, shared by all its connections. Details in 3.5. |
| `PrivateKey` | struct | A saved server identity: the private node key (`Private`) plus the `ConnInfo` (`Public`) that produces its address. It exists so a server can restart with the same address: `tailcat genkey` writes one to `$CONFIG/tailcat/keys/<name>.private.json`, and the server reloads it. Despite the field name, `Public` holds the pre-shared key, so the whole file is secret. `NewPrivateKey()` makes a fresh one; you must fill in the region before it can be used. |
| `NodePublic` | struct wrapper | A node's public key, the identity WireGuard and DERP know a peer by. It embeds Tailscale's `key.NodePublic` and changes only its binary encoding, to the raw 32 bytes without the `nodekey:` text prefix, which keeps addresses short. Clients' public keys are what `AllowClient` / `--allow` / `KeySet` check against. |
| `DiscoPublic` | struct wrapper | The public half of the disco key, which magicsock uses to sign NAT-traversal pings. It is separate from the node key because disco pings travel in cleartext on direct UDP paths, and the node key must stay unguessable. It is derived from the node private key with HMAC (see `DiscoPublicForNode`), so it doesn't need to be stored separately. Wrapped only so it encodes as raw 32 bytes. |
| `PresharedKey` | `[32]byte` type | A random symmetric secret mixed into the WireGuard handshake. Knowing the server's public key alone is not enough to connect; you also need this value, which only travels inside the address. It also provides post-quantum protection for recorded traffic. There is one per server, shared by all clients. Encoded as raw bytes in addresses and as `psk:<64 hex>` in JSON key files. |
| `KeySet` | struct | A thread-safe set of client public keys, built to plug straight into `Server.AllowClient` (`s.AllowClient = set.Contains`). Use it when you have a fixed or hand-managed allowlist and don't need a custom callback. An empty set admits nobody, whereas a nil `AllowClient` admits everyone. Removing a key does not kick a connected client; call `Server.DisconnectClient` too. |
| `SSHOptions` | struct | Configures the built-in SSH server that `Server.SSHConnHandler` returns. Fields: `Shell` (allow interactive shells and client commands), `Exec` (force every session to run one fixed command, which disables everything else), `AuthorizedKeys` (OpenSSH public keys clients must present; if empty, the WireGuard tunnel identity is trusted on its own), and `Files` (limit SFTP to one directory and mode). This is what powers `tailcat serve ssh` / `no-auth-ssh`. |
| `FileService` | struct | Describes an SFTP-only file share: a directory (`Dir`) and what clients may do in it (`Mode`). Paths are resolved through Go's `os.Root`, so clients can't escape the directory with `..` or symlinks. Used as `SSHOptions.Files`; it powers `tailcat serve files` and `tailcat recv`. |
| `FileServeMode` | enum (`byte`) | What a `FileService` permits. `FileServeRO`: list, stat, and read only. `FileServeRW`: full read/write. `FileServeWO`: a flat drop box; clients can upload single files but can't list, read, or overwrite anything, and each upload is saved under a unique server-generated name. `FileServeWOPlus`: a write-only drop box that also accepts directory trees and keeps the requested names, which means clients can learn whether some names already exist. |
| `PingResult` | struct | The result of `Client.Ping`. It has one field, `Latency`: the round-trip time of a meow ping and its ack through the DERP relay. It measures the relayed path only; use `Client.DiscoPing` to see whether a direct path exists. |
| `DERPMapURL` | `string` type | Pass it as an option to `ConnInfo.Expand`, `FetchDERPMap`, or `Addr.Resolve` to fetch the relay list from your own URL instead of `https://tailcat.dev/derpmap.json`, for example when you run your own DERP servers. On `Server`/`Client` you set the `DERPMapURL` field instead. |
| `ExpandForServer` | var (option) | A marker option passed to `ConnInfo.Expand` when a server (not a client) is fetching the DERP map. It sends a hint header so the map service can tell the two apart. `Server.Start` passes it automatically; you normally don't need it. |
| `Verbose` | `bool` var | Global switch that prints extra diagnostics while picking the lowest-latency DERP region. Debug only. |

### 3.3 Interfaces

| Interface | Definition | Implemented by / used in | Description |
|---|---|---|---|
| `ConnPacketConn` | `interface { net.Conn; net.PacketConn }` | Returned by `Client.DialUDP` / `DialUDPPort`. Passed to `Server.OnUDP` / `OnUDPForward` handlers and `ProxyPacketConns`. | A connected datagram socket. `Read`/`Write` preserve UDP datagram boundaries, and the `net.PacketConn` methods are there for packet-oriented code. On an incoming server flow, `LocalAddr` is the destination endpoint and `RemoteAddr` is the source endpoint. |
| `ContextListener` | `interface { net.Listener; AcceptContext(context.Context) (net.Conn, error) }` | Listeners returned by `Server.Listen` (type-assert to get it). | A listener whose pending accepts can be cancelled through a context without closing the listener. |
| `DERPMapCache` | `interface {`<br>`Get(url string) (data []byte, etag string, storedAt time.Time, ok bool)`<br>`Put(url string, data []byte, etag string) error`<br>`}` | Your own implementation, set on `Server.DERPMapCache` / `Client.DERPMapCache` or passed as an option to `ConnInfo.Expand` / `FetchDERPMap`. The CLI ships an on-disk implementation. | Stores raw DERP-map JSON plus its ETag. Implementations only store bytes; the fetcher applies the freshness policy (see 3.1). Without one, a process-wide in-memory cache is used. |

### 3.4 `Server`

Fields are configuration and must be set **before** `Start` or the first `Listen`.

| Field | Type | What it does |
|---|---|---|
| `Key` | `key.NodePrivate` | Server identity. Zero means a new ephemeral key is generated at start. |
| `PresharedKey` | `PresharedKey` | WireGuard PSK that clients must know. Zero means generated at start. Persist it together with `Key` to keep the address stable. |
| `DisablePresharedKey` | `bool` | Turns off the PSK layer. Gives shorter, weaker addresses (for clients ≤ v0.5.0). |
| `Logf` | `logger.Logf` | Debug logger. Nil means `log.Printf`. |
| `Region` | `*tailcfg.DERPRegion` | Explicit bootstrap relay. No DERP map is fetched. |
| `RegionID` | `tailcfg.DERPRegionID` | Region from the DERP map, used if `Region` is nil. Zero means the lowest-latency region is picked at start. |
| `DERPMapURL` / `DERPMapCache` | `string` / `DERPMapCache` | Where to fetch the DERP map, and how to cache it. |
| `AllowClient` | `func(key.NodePublic) bool` | Admission hook, called when an unknown client sends a meow ping. Nil means all clients are allowed. Called without locks held, may block, and runs at most one call per key at a time. It is **not** called again for connected clients. |
| `AllowProxy` | `func(netip.AddrPort) bool` | Gate for forwarded (exit-node) TCP/UDP targets. |
| `OnTCP` | `func(port uint16) func(net.Conn)` | Returns the handler for TCP connections to the server's own IP on `port`. A nil handler means a RST is sent. |
| `OnTCPForward` | `func(netip.AddrPort) func(net.Conn)` | Like `OnTCP`, but for connections to **other** destinations relayed through the server (exit-node mode). Setting it widens the filter to admit any destination. |
| `OnUDP` | `func(port uint16) func(ConnPacketConn)` | Handler for one UDP flow (one client src IP:port) to the server. A nil handler means the flow is dropped. |
| `OnUDPForward` | `func(netip.AddrPort) func(ConnPacketConn)` | Like `OnUDP`, for relayed destinations. Widens the filter. |
| `ServedTCPPorts` / `ServedUDPPorts` | `[]filter.PortRange` | Optional defense-in-depth port allowlist in the packet filter. Packets to filtered ports are silently dropped (the client times out, no RST). Ports with a `Listen` listener are always admitted. |
| `UDPIdleTimeout` | `time.Duration` | How long an idle UDP flow stays open. Zero means `DefaultUDPIdleTimeout` (2m). |

| Method | Signature | What it does |
|---|---|---|
| `Start` | `() error` | Fills in defaults for unset fields (key, PSK, logger, region via DERP map + latency probe), then brings up netmon, magicsock, the WireGuard engine, netstack, and the packet filter. Connects to the DERP region and starts handling meow pings. Errors if the server has already started. |
| `StartContext` | `(ctx) error` | `Start` with `ctx` bounding the DERP map fetch and region pick. Cancelling `ctx` later does **not** stop the server. |
| `TailcatAddr` | `() Addr` | Builds the address to hand to clients: server pubkey, disco pubkey, PSK, and the **full embedded region**. Valid only after start. |
| `ConnBlob` | `() ConnBlob` | Deprecated alias of `TailcatAddr`. |
| `Addr` | `() netip.Addr` | The server's tunnel IPv6 address, derived from its pubkey. Valid only after start. |
| `Listen` | `(ctx, network, address) (net.Listener, error)` | Opens a listener on a port of the server's tunnel IP. `network` is `tcp`/`tcp6`/`udp`/`udp6`. `address` is `":port"` (port 0 = pick a free one). For UDP, each `Accept` returns one flow as a `ConnPacketConn`. Auto-starts the server, with `ctx` bounding only that startup. Listener ports take priority over `OnTCP`/`OnUDP` and are always admitted by the filter. The returned value implements `ContextListener`. |
| `SSHConnHandler` | `(SSHOptions) func(net.Conn)` | Returns a handler that serves a TCP conn as an SSH server (gliderlabs/ssh). Host key: an ed25519 key persisted under `$CONFIG/tailcat/ssh`. Auth: if `AuthorizedKeys` is set, the client must match one of them; if empty, the tunnel identity is trusted. With `Shell`, it runs the client's command via the user's shell, or an interactive login shell with a PTY. With `Exec`, a forced command runs for every session. SFTP is served per `Files`, or full-filesystem SFTP if `Files` is nil and `Shell` is on. |
| `HandleTailscaleSSHConn` | `(net.Conn)` | Equivalent to `SSHConnHandler(SSHOptions{Shell: true})(c)`: a shell with no key auth, so the tunnel identity is trusted. On builds without SSH support it just closes the conn. |
| `ExecConnHandler` | `(argv []string) func(net.Conn)` | inetd-style handler. Runs `argv` for each connection, with the conn as its stdin/stdout and the server's stderr. The environment gets `PeerEnv`. Half-closes each direction independently and closes the conn when the command exits. |
| `PeerKey` | `(remote net.Addr) (key.NodePublic, bool)` | Maps an accepted conn's remote address back to the authenticated client node key, by looking it up from the derived IP. |
| `PeerEnv` | `(local, remote net.Addr) []string` | Returns `TAILCAT_PEER_KEY=nodekey:…`, `TAILCAT_REMOTE_ADDR`, and `TAILCAT_LOCAL_ADDR` for child processes. |
| `DisconnectClient` | `(k key.NodePublic) bool` | Removes the client as a WireGuard peer and stops routing its traffic. Existing conns stall rather than being reset. Make `AllowClient` reject the key first, or the client simply reconnects. |
| `Status` | `() *ipnstate.Status` | WireGuard/DERP status, with one `Peer` entry per client. `CurAddr` and `Relay` show whether the path is direct or relayed. |
| `DrainTCP` | `(ctx) error` | Blocks until every netstack TCP conn has fully closed (FIN acked). Call it before process exit as the passive closer. |
| `Close` | `() error` | Closes listeners, the WireGuard engine, and DERP connections. |

### 3.5 `Client`

Fields must be set before the first use. A client starts lazily on the first
`Dial*` or `Ping` call.

| Field | Type | What it does |
|---|---|---|
| `Server` | `Addr` | **Required.** The server to connect to. |
| `Key` | `key.NodePrivate` | Client identity, the key a server's `AllowClient` sees. Zero means ephemeral. |
| `Logf` | `logger.Logf` | Debug logger. Nil means `log.Printf`. |
| `DERPMapURL` / `DERPMapCache` | `string` / `DERPMapCache` | Used only when the address doesn't embed the region. |

| Method | Signature | What it does |
|---|---|---|
| `NewClient` | `(Addr) *Client` | Constructor, equivalent to `&Client{Server: addr}`. |
| `Dial` | `(ctx, network, addr) (net.Conn, error)` | Generic dialer. `addr` is resolved relative to the server. On the first call it parses the address, expands the region if needed, starts the network stack, connects to DERP, and does the meow handshake. |
| `DialTCPPort` | `(ctx, port uint16) (net.Conn, error)` | TCP to `port` on the server's tunnel IP. |
| `DialTCP` | `(ctx, netip.AddrPort) (net.Conn, error)` | TCP to an arbitrary IP:port through the server acting as an exit node. The server needs `OnTCPForward`. IPv4 targets are mapped to NAT64. |
| `DialUDPPort` | `(ctx, port uint16) (ConnPacketConn, error)` | Connected UDP to a server port. One `Write` sends one datagram (max `MaxUDPPayload` = 1232 bytes). |
| `DialUDP` | `(ctx, netip.AddrPort) (ConnPacketConn, error)` | UDP to an arbitrary target via the server. The server needs `OnUDPForward`. |
| `Ping` | `(ctx) (PingResult, error)` | Starts the client if needed, then sends meow pings over DERP (resending on loss) until a meowed ack arrives, which also makes the server add this client as a peer. Returns the DERP round-trip time. Uses a fixed 10s internal timeout. |
| `DiscoPing` | `(ctx) (*ipnstate.PingResult, error)` | Sends a disco ping. The result's `Endpoint` is set if the pong came over a direct path, otherwise `DERPRegionID`/`DERPRegionCode` are set. Repeated calls drive NAT traversal (this is what `tailcat ping --until-direct` uses). |
| `PublicKey` | `() key.NodePublic` | The client's public key. Generates the ephemeral key on first call if `Key` is zero. |
| `DERPRegion` | `() *tailcfg.DERPRegion` | The relay region in use. Nil before start, or if start failed. |
| `DrainTCP` | `(ctx) error` | Waits until no client TCP conn has unsent or unacked segments. Call it before exit so the final ACK isn't lost. |
| `Close` | `() error` | Shuts down the WireGuard engine and DERP connections. |

### 3.6 Methods on other types

| Method | Signature | What it does |
|---|---|---|
| `ParseAddr` | `(Addr) (ConnInfo, error)` | Strips the `tc` prefix, base64url-decodes, CBOR-decodes the wire struct, then restores the elided fields (region/node IDs, codes, names). `ParseConnBlob` is a deprecated alias. |
| `ParseAddrRaw` | `(Addr) (any, error)` | Decodes to the raw wire struct without restoring fields. Used for JSON display (`tailcat parse`). |
| `ConnInfo.Addr` | `() Addr` | The inverse of `ParseAddr`: zeroes redundant fields, CBOR-encodes, base64url-encodes, and prepends `tc`. `ConnBlob()` is a deprecated alias. |
| `ConnInfo.Expand` | `(ctx, opts ...any) error` | Fills `Region` from the DERP map when only `RegionID` is set (no-op if `Region` is already set). `RegionID == -1` means pick by latency probe. Options: `DERPMapURL`, `*tailcfg.DERPMap` (use it instead of fetching), `ExpandForServer`, `DERPMapCache`. |
| `Addr.Resolve` | `(ctx, opts ...any) (Addr, error)` | Turns a short address into a self-contained full one: expands it, trims the region to ≤2 nodes, and clears `RegionID`. Returns the address unchanged if it is already full. Backs `tailcat resolve`. |
| `KeySet.Add` / `Remove` / `Contains` | `(key.NodePublic)` | Mutex-guarded set operations. `Contains` is meant for `Server.AllowClient`. An empty set allows **no one**, unlike a nil `AllowClient`. |
| `NewPrivateKey` | `() *PrivateKey` | New node key plus PSK. The caller must fill in the DERP region before the key can be used. |
| `NewPresharedKey` | `() PresharedKey` | 32 random bytes. |
| `PresharedKey.IsZero` / `Equal` | | Zero check and comparison. |
| `PresharedKey.MarshalBinary` / `UnmarshalBinary` | | Raw 32 bytes, used in CBOR. |
| `PresharedKey.MarshalText` / `UnmarshalText` | | `psk:<hex>`, used in JSON key files. |
| `NodePublic.MarshalBinary` / `UnmarshalBinary`, `Equal` | | Raw 32-byte form, with no `nodekey:` prefix. |
| `DiscoPublic.MarshalBinary` / `UnmarshalBinary`, `Equal` | | Raw 32-byte form. |
| `DiscoPublicForNode` | `(key.NodePrivate) DiscoPublic` | Derives the disco public key from a node key (HMAC derivation in 3.1). Needed when you build a `ConnInfo` by hand. |

### 3.7 Package-level functions and constants

| Symbol | What it does |
|---|---|
| `DefaultDERPMapURL` | `"https://tailcat.dev/derpmap.json"` |
| `DefaultUDPIdleTimeout` | `2 * time.Minute` |
| `MaxUDPPayload` | `1232`: 1280 IPv6 minimum MTU − 40 IPv6 header − 8 UDP header. |
| `FetchDERPMap(ctx, opts...)` | Fetches and decodes the DERP map, using the cache/ETag policy from 3.1. Accepts the same options as `Expand`. |
| `PickBestRegion(ctx, dm)` | Runs a netcheck over the regions in `dm` and returns the lowest-latency region ID. Returns `0` with a nil error if no latencies were usable. |
| `ProxyConns(a, b net.Conn)` | Copies data both ways. When one direction reaches EOF, it propagates a TCP half-close (`CloseWrite`) instead of tearing the whole connection down, then closes both conns once both directions finish. |
| `ProxyPacketConns(a, b ConnPacketConn)` | Copies whole datagrams both ways until either socket fails or closes, then closes both. Uses max-size buffers so datagrams are never split or truncated. |
| `EncodeMeowPing(nodePub, discoPub)` | Builds a meow ping packet (format in 3.1). |
| `EncodeMeowed()` | Builds a meowed ack packet. |
| `IsMeowPacket(pkt)` / `IsMeowedPacket(pkt)` | Checks for the `meow` magic, and for the ack type. |
| `ParseMeowPing(pkt)` | Extracts `(nodePub, discoPub, ok)`. Rejects a zero disco key. |
| `ValidateSSHAuthorizedKeys([]string)` | Checks that the text has at least one valid key and only blank lines, comments, or OpenSSH key lines. Rejects key options, because the server doesn't enforce them. |
| `SupportsSSHServer()` | Reports whether this platform build includes the SSH server. |
| `README` | The embedded README text. |

### 3.8 Minimal example

```go
// server
s := &tailcat.Server{}
s.Start()
fmt.Println(s.TailcatAddr())
ln, _ := s.Listen(ctx, "tcp", ":80")
http.Serve(ln, handler)

// client
c := tailcat.NewClient(addr)
defer c.Close()
conn, _ := c.DialTCPPort(ctx, 80)
```
