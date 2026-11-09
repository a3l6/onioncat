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

### Core types

| Symbol | Kind | Description |
|---|---|---|
| `Addr` | `string` type | A tailcat address. `ConnBlob` is a deprecated alias. |
| `ConnInfo` | struct | Decoded address: `ServerPublic`, `ServerDiscoPublic`, `PresharedKey`, `Region` / `RegionID`. Methods: `Addr()`, `Expand(ctx, opts...)` (embeds DERP info, like `tailcat resolve`). |
| `ParseAddr(Addr) (ConnInfo, error)` | func | Decodes an address. `ParseAddrRaw` returns the raw wire struct. |
| `Server` | struct | The listener. Its zero value works. See the next table. |
| `Client` | struct | The dialer. Only the `Server` field is required. See below. |
| `NewClient(Addr) *Client` | func | Shorthand for `&Client{Server: addr}`. |
| `PrivateKey` | struct | `{Private key.NodePrivate; Public ConnInfo}`, a saved node identity. `NewPrivateKey()`. `Public` contains the PSK, so keep it secret. |
| `PresharedKey` | type | WireGuard PSK. `NewPresharedKey()`. |
| `KeySet` | struct | Concurrency-safe pubkey set with `Add`, `Remove`, `Contains`. Typical use: `s.AllowClient = set.Contains`. |
| `SSHOptions` | struct | Config for `Server.SSHConnHandler`: `Shell bool`, `Exec []string` (ForceCommand), `AuthorizedKeys []string`, `Files *FileService`. |
| `FileService` | struct | `{Dir string; Mode FileServeMode}`, an SFTP root confined via `os.Root`. |
| `FileServeMode` | enum | `FileServeRO`, `FileServeRW`, `FileServeWO` (flat drop box), `FileServeWOPlus` (recursive drop box). |
| `PingResult` | struct | `{Latency time.Duration}` from `Client.Ping`. |
| `DERPMapURL` | `string` type | Option you can pass to `ConnInfo.Expand` (and in `FetchDERPMap`'s `opts ...any`) to fetch the DERP map from an alternate URL. |

### Interfaces

| Interface | Definition | Implemented by / used in | Description |
|---|---|---|---|
| `ConnPacketConn` | `interface { net.Conn; net.PacketConn }` | Returned by `Client.DialUDP` / `DialUDPPort`. Passed to `Server.OnUDP` / `OnUDPForward` handlers and `ProxyPacketConns`. | A connected datagram socket. `Read`/`Write` preserve UDP datagram boundaries, and the `net.PacketConn` methods are there for packet-oriented code. On an incoming server flow, `LocalAddr` is the destination endpoint and `RemoteAddr` is the source endpoint. |
| `ContextListener` | `interface { net.Listener; AcceptContext(context.Context) (net.Conn, error) }` | Listeners returned by `Server.Listen` (type-assert to get it). | A listener whose pending accepts can be cancelled through a context without closing the listener. |
| `DERPMapCache` | `interface {`<br>`Get(url string) (data []byte, etag string, storedAt time.Time, ok bool)`<br>`Put(url string, data []byte, etag string) error`<br>`}` | Your own implementation, set on `Server.DERPMapCache` / `Client.DERPMapCache` or passed as an option to `ConnInfo.Expand` / `FetchDERPMap`. The CLI ships an on-disk implementation. | Stores raw DERP-map JSON plus its ETag. Without one, a process-wide in-memory cache is used, so implement it to persist across processes. The fetcher sets the freshness policy: a map younger than 1h is used without any network traffic, an older one is revalidated with `If-None-Match`, and a stored map of any age is the fallback when a fetch fails. |

### `Server`

| Field / Method | Type / Signature | Description |
|---|---|---|
| `Key` | `key.NodePrivate` | Server identity. Zero means ephemeral. |
| `PresharedKey` | `PresharedKey` | Zero means generated. Restore it with `Key` to keep the address stable across restarts. |
| `DisablePresharedKey` | `bool` | Shorter, less secure addresses (works with clients ≤ v0.5.0). |
| `Logf` | `logger.Logf` | Debug logger. Nil means `log.Printf`. |
| `Region` / `RegionID` | `*tailcfg.DERPRegion` / `tailcfg.DERPRegionID` | Bootstrap relay. If both are unset, the nearest region is picked by latency. |
| `DERPMapURL`, `DERPMapCache` | `string`, `DERPMapCache` | DERP map source. |
| `AllowClient` | `func(key.NodePublic) bool` | Admission hook. Nil allows all. |
| `AllowProxy` | `func(netip.AddrPort) bool` | Allows exit-node / proxy targets. |
| `OnTCP` / `OnUDP` | `func(port uint16) handler` | Handlers for connections to the server node itself. A nil handler means RST/drop. |
| `OnTCPForward` / `OnUDPForward` | `func(netip.AddrPort) handler` | Handlers for relayed (subnet/exit) traffic. |
| `ServedTCPPorts` / `ServedUDPPorts` | `[]filter.PortRange` | Ports advertised as served. |
| `UDPIdleTimeout` | `time.Duration` | Default `DefaultUDPIdleTimeout` (2m). |
| `Start()` / `StartContext(ctx)` | `error` | Brings the server up. |
| `TailcatAddr()` | `Addr` | The address to give to clients. |
| `Listen(ctx, network, address)` | `(net.Listener, error)` | Standard `net.Listener` on the tunnel. Takes priority over `OnTCP` for its port. |
| `SSHConnHandler(SSHOptions)` | `func(net.Conn)` | Built-in SSH/SFTP server handler. |
| `ExecConnHandler(argv)` | `func(net.Conn)` | inetd-style handler. |
| `PeerKey(remote)` / `PeerEnv(local, remote)` | | Identify the peer of a connection. |
| `DisconnectClient(k)` | `bool` | Drops a connected client. |
| `Addr()`, `Status()`, `DrainTCP(ctx)`, `Close()` | | Tunnel IP, status, graceful drain, shutdown. |

### `Client`

| Field / Method | Type / Signature | Description |
|---|---|---|
| `Server` | `Addr` | **Required.** Target address. |
| `Key` | `key.NodePrivate` | Client identity. Zero means ephemeral. |
| `Logf`, `DERPMapURL`, `DERPMapCache` | | Same meaning as on `Server`. |
| `Dial(ctx, network, addr)` | `(net.Conn, error)` | Generic dial. The tunnel is set up lazily on first use. |
| `DialTCPPort(ctx, port)` / `DialTCP(ctx, ap)` | `(net.Conn, error)` | TCP to a server port, or to `ip:port` via an exit node. |
| `DialUDPPort(ctx, port)` / `DialUDP(ctx, ap)` | `(ConnPacketConn, error)` | UDP equivalents. |
| `Ping(ctx)` | `(PingResult, error)` | Relay round-trip check. |
| `DiscoPing(ctx)` | `(*ipnstate.PingResult, error)` | Path ping (DERP vs direct). |
| `PublicKey()`, `DERPRegion()`, `DrainTCP(ctx)`, `Close()` | | Introspection and shutdown. |

### Helpers and constants

| Symbol | Description |
|---|---|
| `DefaultDERPMapURL` | `"https://tailcat.dev/derpmap.json"` |
| `DefaultUDPIdleTimeout` | `2 * time.Minute` |
| `MaxUDPPayload` | `1232`, the largest datagram that fits the tunnel MTU. |
| `FetchDERPMap(ctx, opts...)` | Fetches a `*tailcfg.DERPMap`. |
| `PickBestRegion(ctx, dm)` | Picks the lowest-latency region ID. |
| `ProxyConns(a, b)` / `ProxyPacketConns(a, b)` | Bidirectional copy helpers. |
| `ValidateSSHAuthorizedKeys([]string)` | Validates authorized_keys text. |
| `SupportsSSHServer()` | Reports whether this platform has the SSH server. |
| `README` | The embedded README text. |

### Minimal example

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
