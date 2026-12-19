<div align="center">

<img src="docs/img/logo.svg" alt="RosPanel" width="120" height="120">

# RosPanel

**Self-hosted VPN control panel built on Xray-core — from a single personal server to a network of nodes.**

![Release](https://img.shields.io/github/v/release/AppsGanin/rospanel?label=release&sort=semver&color=2ea44f)
![Downloads](https://img.shields.io/github/downloads/AppsGanin/rospanel/total?label=downloads&color=6f42c1)
![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![Xray-core](https://img.shields.io/badge/Xray--core-v26.11.9-2b2b2b)
![React](https://img.shields.io/badge/UI-React%20%2B%20Vite%20%2B%20Tailwind-61DAFB?logo=react&logoColor=white)
![Platform](https://img.shields.io/badge/platform-Linux-555?logo=linux&logoColor=white)
![Deploy](https://img.shields.io/badge/deploy-single%20binary%20%7C%20Docker-2496ED?logo=docker&logoColor=white)

**English** · [Русский](README-RU.md) · [简体中文](README-ZH.md) · [العربية](README-AR.md) · [فارسی](README-FA.md) · [Documentation](https://appsganin.github.io/rospanel/)

[What it is](#what-it-is) · [Where to get a server](#️-where-to-get-a-server) · [Quick start](#-quick-start) · [Features](#-features) · [CLI](#️-cli) · [Architecture](#-architecture) · [Disclaimer](#️-disclaimer) · [Development](#-development) · [Support](#-support-the-project)

</div>

---

## What it is

**RosPanel** is a self-hosted VPN control panel built on
[Xray-core](https://github.com/XTLS/Xray-core). A single process serves several protocols at
once, and the panel gives you a web interface for users, subscriptions, plans and payments,
routing, statistics, backups and branding — no hand-editing of config files. When one server
is no longer enough, the same panel grows into a **network of servers**: add nodes and every
user is served by all of them.

**Self-contained:** one static binary — no nginx, no certbot, no third-party scripts. The
panel issues its own TLS via ACME, and **a domain is optional**: the certificate will be
issued for a bare IP too. The panel is reachable at its own address right after install — no
DNS, no reverse proxy, no SSH tunnels. The Xray config is generated from the panel's state
(you never touch JSON by hand), users are added and removed on the fly without dropping
anyone else's connections, and if the database gets corrupted the panel brings itself back up
from the last backup.

> [!NOTE]
> This is a **control plane**, not a VPN client. It configures and operates your own server.
> The project is intended for educational and research use (see [Disclaimer](#️-disclaimer)).

---

## 🖥️ Where to get a server

The cheapest VPS is enough: 1 vCPU, 1 GB RAM, any Linux — that covers both the panel and
Xray for dozens of users.

**If you haven't picked a host yet, sign up through the links below.** It's a free way to
support the project: the price is the same for you, and a share of the rent goes into the
panel's development.

[VDSina](https://www.vdsina.com/?partner=nmzki7z7tu) ·
[Aeza](https://aeza.net/?ref=375522) ·
[NetGrid](https://netgrid.host/ru?from=3491)

Thanks to everyone who signs up through them 🙏

---

## 🚀 Quick start

### Option 1 — install script (recommended)

One command: downloads the release, installs a systemd service and `nftables` (if missing), starts
it and prints the login.

```bash
curl -Ls https://raw.githubusercontent.com/AppsGanin/rospanel/main/install.sh | sudo bash
```

**A domain is optional.** The script will ask for one: if you have a domain, enter it; if you
don't, just press Enter and the panel comes up on the server's IP. It gets a Let's Encrypt
certificate either way — certificates are issued for IP addresses as well, so no browser
warnings.

You can set the domain up front and skip the question:
`curl -Ls … | sudo ROSPANEL_HOST=vpn.example.com bash`.

### Option 2 — binary + systemd by hand

```bash
# download the latest release (replace amd64 with arm64 for ARM servers)
curl -fsSL -o rospanel \
  https://github.com/AppsGanin/rospanel/releases/latest/download/rospanel-linux-amd64
chmod +x rospanel

# install as a service (copies the binary to /usr/local/bin, writes a systemd unit, starts it)
sudo ./rospanel install
#   with a domain right away:  sudo ROSPANEL_HOST=vpn.example.com ./rospanel install

# the login and the secret path are printed ONCE:
journalctl -u rospanel | grep -A6 FIRST-RUN
```

### Option 3 — Docker

```bash
docker run -d --name rospanel \
  --network host \
  --cap-add NET_ADMIN \
  --device /dev/net/tun \
  -v rospanel-data:/data \
  ghcr.io/appsganin/rospanel:latest

docker logs rospanel | grep -A6 FIRST-RUN
```

> [!NOTE]
> `--network host` is required so Xray can listen on 443/TCP, 80/TCP and the Hysteria2 UDP
> ports directly; `NET_ADMIN` lets the panel manage firewall rules: port hopping and
> connection limits and brute-force bans (nftables). `--device /dev/net/tun` is what the
> AmneziaWG lane needs to create its tunnel — a container gets no TUN device without it,
> and the capability alone is not enough. Drop the flag only if you never enable that lane.

### 🔑 Default login

| Field       | Value        |
| ----------- | ------------ |
| Username    | `admin`      |
| Password    | `admin`      |
| Panel path  | `/rospanel/` |

Right after install the panel is available at `https://<domain-or-IP>/rospanel/`. The exact
link is also in the log (`journalctl -u rospanel | grep -A6 FIRST-RUN` or
`docker logs rospanel | grep -A6 FIRST-RUN`).

On first login the setup wizard **forces a password change** and offers to **replace the panel
path with a random secret** — the default `admin/admin` and `/rospanel/` only work up to that
step.

> [!IMPORTANT]
> After the change the panel is reachable **only via the secret path** — the root serves a
> decoy page. Without knowing `/<secret>/` there is no login form to find.

### 🌐 Adding a node

A node is a **clean Ubuntu server** running the same binary in node mode: the panel generates
its config, there is nothing to set up separately. Everything starts in the UI:
**Servers → Add node**, where you enter a name and the node's domain or IP. From there you
have two options.

**Option 1 — install command.** The panel shows a ready one-liner; run it on the node's server
as root:

```bash
curl -Ls https://raw.githubusercontent.com/AppsGanin/rospanel/main/install.sh \
  | sudo bash -s -- --join 'https://<panel>/<node-api-path>/v1/join#<token>'
```

Copy the command **whole, from the dialog** — both the address and the token are filled in
automatically. The token is shown **once** and lives for 24 hours; `<node-api-path>` is a
separate unguessable segment for node sync (neither the panel path nor the REST API path:
changing either one won't detach your nodes). If the panel runs on a bare IP (certificate not
from a public CA), the panel adds `--insecure` to the command itself.

**Option 1b — Docker.** Same image as the panel, run in node mode. `node install` writes a
systemd unit a container has nowhere to put, so the join goes in the environment instead: it
is used only when the volume has no `node.json` yet, so the container can be recreated at
will and a spent token in the compose file changes nothing.

```yaml
services:
  node:
    image: ghcr.io/appsganin/rospanel:latest
    command: node run
    network_mode: host          # Xray binds 443/TCP, 80/TCP and the Hysteria2 UDP ports
    cap_add: [NET_ADMIN]        # nftables: per-IP limits, port hopping
    devices: [/dev/net/tun]     # AmneziaWG's tunnel; omit if that lane stays off
    environment:
      ROSPANEL_JOIN: 'https://<panel>/<node-api-path>/v1/join#<token>'
      # ROSPANEL_JOIN_INSECURE: "1"   # only if the panel is still on a self-signed cert
    volumes: [rospanel-node:/data]
    restart: unless-stopped
volumes:
  rospanel-node:
```

The panel's **Update node** button swaps the binary inside the container and exits, so the
restart brings back the image's version — update a Docker node with `docker pull` and a fresh
container instead. The volume keeps the identity, so it does not re-join.

**Option 2 — install over SSH.** The "Install over SSH" tab in the same dialog: the panel logs
into the server itself (address, port, user + password **or** a PEM private key), uploads
**its own** binary and installs the agent — with a live install log. The node version is
guaranteed to match the panel's. **SSH credentials are never stored.**

A few seconds after install the node shows up in the list as online: it reaches out to the
panel over outbound HTTPS, so the panel needs no inbound access to it and there is nothing to
forward.

```bash
systemctl status rospanel-node        # node service
journalctl -u rospanel-node -f        # agent log
rospanel node status                  # local status
```

> [!NOTE]
> One server is **either** a panel **or** a node: they share port 443. If the panel service is
> already on the machine, `node install` will disable it.

---

## ✨ Features

#### 🔐 Protocols, masquerading, TLS

One config, one set of credentials: **VLESS-Vision** (TCP/443 + uTLS), **VLESS-XHTTP-REALITY**
(masquerading as someone else's TLS), **Hysteria2** (UDP + port hopping). On top of that —
**custom inbounds** on every server: VLESS / Trojan / Hysteria2 over any transport (TCP,
WebSocket, XHTTP, gRPC, HTTPUpgrade) and **Shadowsocks-2022** (raw TCP) — with their own port, REALITY keys, hop range and
**fine-grained transport tuning** (XHTTP `extra`, HTTP masquerading, sockopt, extra TLS
fields) — as individual fields or raw JSON; the config is validated on the target machine
itself (`xray -test` + port bind) before saving, and combinations a client can't handle are
silently kept out of Clash/sing-box subscriptions. A **"Reset to factory defaults"** button in
the connections editor puts protocols, ports, fingerprints and anti-DPI back to what a
fresh install has and removes the server's custom inbounds (REALITY/AmneziaWG keys and the
REALITY donor and port stay; the
master snapshots its config first). The panel hides behind a **secret path**;
any other path serves a decoy site (12 templates). **Probe detection** notices an IP that
scans for the hidden panel — one that requests many distinct paths the decoy doesn't have —
and records it for the operator to review; the reply never changes, so a scanner still sees
only the decoy and the masquerade holds. Optionally it also **drops the IP at the firewall**
(nftables) and/or sends a **daily digest** of new scanners — both off by default, recording alone
is the safe baseline. TLS out of the box — **ACME** (Let's
Encrypt / ZeroSSL) with auto-renewal; the certificate can also be issued **for a bare IP, with
no domain and no DNS**.

**What a scanner sees.** The decoy answers over HTTP/3 too: Hysteria2 serves the same site on UDP
as on TCP. It does not advertise that with `Alt-Svc` — a browser that learned it would send the panel
and `/sub/` requests over HTTP/3 too, where only the decoy answers. A fresh install draws its own REALITY donor and puts the lane on 443 — the port a
client is least likely to find blocked. There the front carries both listeners: a
ClientHello naming one of the REALITY donor SNIs goes to REALITY, everything else — the
panel's own name, an address with no name — to the decoy, so the lane masks as a donor,
never as the server's own name. A lane given a port of its own names the server's domain
instead, and a probe gets the server's real certificate. Diagnostics warn about what gives a server away: a self-signed
certificate and a domain with words like `vpn` or `proxy` in it — the name lands in the public
certificate transparency logs.

**Hysteria2 obfuscation (Salamander).** Hysteria2 is QUIC, and the QUIC handshake is
the one thing a DPI box can recognise about the lane before any traffic flows. Turn it
on and every datagram is XORed with a pre-shared key, so nothing on the wire looks like
a handshake. The key is **generated by the panel, never typed** — like the REALITY
material — and it goes into every link and profile the panel hands out, so clients pick
it up on their next subscription refresh. Available on the built-in lane and on any
custom Hysteria2 inbound, each with its own key.

**AmneziaWG 3.1** is the fourth built-in lane: WireGuard whose handshake hides behind junk
packets and random-looking headers, for the AmneziaVPN and AmneziaWG apps. 3.1 adds header
protection — the parts of the packet header that stayed in the clear were a static fingerprint
a DPI box could match without ever seeing a handshake — plus padding on all four message types,
headers drawn from a band rather than fixed, and timers spread instead of constant, so a session
has no period to lock onto. Ahead of every handshake the client also sends a short chain of decoy datagrams
(I1/I2) shaped like an ordinary UDP protocol — a QUIC Initial, a DNS query or a STUN
binding request, one profile drawn per server — so the first packet of a new flow is
something a DPI box recognises rather than an unknown blob. The panel generates them;
there is nothing to paste, and the parts a protocol leaves free (connection ids, query
names, transaction ids) are redrawn on every packet rather than captured once. It needs
Amnezia VPN 5.0.1.5 or newer; a server whose parameters
were generated before 3.1 keeps running them unchanged until you regenerate it, and regenerating
invalidates the configs already handed out for that server, as it always has. The protocol engine
(amneziawg-go) runs inside the panel process — no daemon, no extra binary — one tunnel per
server (master and every node), each with its own
keypair and obfuscation parameters the panel generates; a user is a peer on every server they
are allowed on, with one keypair and one tunnel address everywhere. Switch it on under
*Connections* like any other lane (the UDP port is picked high and random rather than 51820,
which needs no handshake to spot); users get the config as a file or a QR on the subscription
page and in their card, and the access groups, device limit, traffic accounting and online
status treat it exactly like the Xray lanes. Needs `/dev/net/tun` and `CAP_NET_ADMIN`, which
the installed service has; in Docker pass them yourself (`--device /dev/net/tun --cap-add
NET_ADMIN`), as a container is given no TUN device by default. `nftables` for the tunnel's NAT.

**NaiveProxy** is a built-in lane on the VLESS-TCP-TLS port: a client with Chrome's network stack,
served by the decoy site behind :443 with the same certificate. Routing, traffic accounting, limits
and cut-off work as on the other lanes. The login is `u<id>`, the password the user's UUID. In the
subscription it goes to the clients that import it — Shadowrocket (as `http2://`), v2rayN, Karing,
Throne, Exclave — when the certificate is trusted (a domain or a Let's Encrypt IP certificate).
Shadowrocket and Throne also carry UDP through it (UDP over TCP), so calls work.

**mieru** is a built-in lane on a TCP port of its own, picked automatically. The login is `u<id>`,
the password the user's UUID; routing, traffic accounting, limits and cut-off work as on the other
lanes. In the subscription it goes to the clients that import it — the Clash profile for clients
whose version proves their core has it (mihomo itself, FlClash, FlClashX, Koala Clash, Clash Verge
Rev, Mihomo Party, Sparkle, ClashMetaForAndroid, ClashMi), a `mierus://` link for Shadowrocket,
Throne, Exclave and Karing.

**AnyTLS** is a built-in lane on the VLESS-TCP-TLS port, behind the same certificate and decoy
site; the password is the user's UUID. It goes to sing-box clients, the Clash profile (mihomo
cores that have it), v2rayN, Shadowrocket, Throne, Exclave, Karing and NekoBox, when the certificate is trusted.

**VLESS-XHTTP-TLS** is a built-in lane on the VLESS-TCP-TLS port, behind the decoy on a secret path of its own, with the same domain and certificate.

**TrustTunnel** (AdGuard's protocol) is a built-in lane on the VLESS-TCP-TLS port over HTTP/2,
behind the same certificate and decoy site: TCP and UDP, the login `tt-u<id>`, the password the
user's UUID. Requires a domain with a trusted certificate: the apps do not connect to an IP. Its
apps (TrustTunnel for iOS, Android, macOS, the CLI client) import the `tt://` link from the
subscription page; Throne (from 1.2.0; Android from 2.0.0), Exclave (from 0.17.19), LxBox (from 2.25.19), Shadowrocket and NyameBox (from 5.11.28) get it in the subscription, mihomo cores from 1.19.21 in Clash (ClashMetaForAndroid 2.11.24+, FlClash 0.8.93+, Clash Verge Rev 2.4.7+, Clash Party 1.9.3+, FlClashX, ClashMi).

**MTProto (Telegram proxy)** is a built-in lane on a TCP port of its own, picked automatically, on
by default: Telegram itself connects through the server, no VPN app needed. Fake TLS with a secret
per user, derived from their UUID — a disabled user loses it, a UUID reset changes it. The secret
names the server's domain (its SNI or host), or, without one, a name that resolves to its address
(`<ip>.sslip.io`) — never another site's, which DPI drops; the name is kept from the first start and
changes only in *Connections*, since every proxy users added carries it. Anything that is not a
client of the proxy is handed to that site. Traffic goes out through Xray, so routing, accounting,
limits and cut-off work as on the other lanes. The subscription page has the proxy per server: a QR,
*Add to Telegram* and the t.me link.


**TURN-VK (WireGuard over calls)** *(experimental: it may change or be removed in a future
release)* is a custom-inbound protocol for mobile networks that let
through nothing but a whitelist. To the network it is a call. The relay speaks
[Free Turn Proxy](https://github.com/samosvalishe/free-turn-proxy)'s masked wire — every datagram
sealed as the RTP/Opus audio of a WebRTC call (`rtpopus3`, a key the panel generates) — because
VK shapes TURN traffic that does not look like a call's media; plain vk-turn-proxy DTLS is still
served on the same port. The panel runs the relay itself (in-process, on the master and on nodes)
and hands the packets to Xray's own WireGuard inbound on loopback, so the lane is an Xray inbound
like any other: users added and removed live without touching anyone else's session, access
groups, routing (WARP, proxy lanes, blocks), per-user traffic and online status. Users are peers
by the same key and tunnel address they have on AmneziaWG — nothing new to issue. Create it under
*Connections → custom inbounds* (protocol *TURN-VK*, UDP port 56000 by default, an
optional VK call link to hand out); on the subscription page users get one-tap import links that
add the whole server to an app with WireGuard built in — `vkturnproxy://` for
[VK Turn Proxy](https://github.com/anton48/vk-turn-proxy-ios) on iOS (TestFlight), `freeturn://` for
[Free Turn Proxy](https://github.com/samosvalishe/turn-proxy-android) on Android (and its command-line
client on computers), and `wingsv://` for [WINGS V](https://github.com/WINGS-N/WINGSV) on Android and
[WINGS V DeX](https://github.com/WINGS-N/WINGSV_DeX) on Windows and Linux, which does not speak the
mask and connects unmasked — and, under *Manual setup*, the relay address, the call link and a
plain WireGuard config pointed at a TURN client.

**WireGuard** — plain WireGuard among the custom inbounds, with no relay and no masking: Xray
listens on the public UDP port itself (51820 by default) and the client connects straight to it, so
any WireGuard app works. Created under *Connections → custom inbounds* (protocol *WireGuard*); the
panel mints the server key. A peer is the same key and tunnel address the user already has for
AmneziaWG and TURN-VK, so nothing new is handed out; access groups, routing, traffic accounting,
online status and the device limit work as for every other inbound, and users are added and removed
live. The subscription page carries the config as a file and a QR; the protocol is in no
subscription format (Clash, sing-box, links). The port must be open for UDP. DPI recognises plain
WireGuard easily — use AmneziaWG on censored networks.

#### 👤 Users

Traffic and time limits with auto-disable and quota auto-reset (day/week/month/year). A disabled
user, or one out of traffic, also loses the connections they already hold open; quotas are
checked every 10 seconds, on the master and on nodes. And,
instead of an end date, a **term that starts on the first connection**: N days that do not run
while a key sits unused and begin with its first connection (extending adds days to such a term,
a tariff replaces it with its own), a
**device limit** (see *Device limits* below for what each counts) and a per-user
**speed cap**. Traffic accounting via Xray Stats, online status, connection
list; expired users can be auto-deleted. Every user carries an operator's **note** (where they
came from, what was agreed — panel and API only, never shown to the client) and **tags** (`vip`,
`reseller-a`) that the list filters on and the search covers, along with the Xray client id
(`u12`) shown next to the name so a log line maps to an account at a glance. **Import and
export**: the users page reads a **Marzban** database or `GET /api/users` dump, a **Marzneshin**
database, a **Rebecca** database, a **Remnawave** API dump, a **3x-ui** `x-ui.db`, and this panel's **own export** — and
writes that export with one button. Users arrive with the **same UUIDs and passwords** (for
Marzneshin a fresh UUID is minted and the key moves as the subscription token, so the client
refreshes into it), limits, expiry (a term that starts on the first connection
too — Marzban's `on_hold`, 3x-ui's "start after first use"), used traffic, notes and tags, so nobody
re-adds a server in their app; the subscription token comes across too where the source has one
(3x-ui's `subId`, Marzneshin's key, Marzban's dump, and always from this panel's own export), so moving a domain to
a new install keeps every existing subscription link working. A user already here (same UUID) is
skipped, so running the file twice doubles nobody, a token another user holds is replaced rather
than refused, and an uploaded file is deleted the moment it has been read. Search and filters
stay fast with hundreds of users,
and **bulk operations** (enable/disable/reset/extend/delete) go through a single Xray reload.
The dashboard shows CPU / RAM / swap / disk and VPN traffic in real time. A **connection
map** breaks down where clients connect from — distinct source IPs per **country** (from the
same geoip database Xray routes with) and per **network operator / ASN** (from a free
iptoasn table the panel fetches itself); no external service.

**Clients and protocols.** The user card's devices are the addresses the account connects from, and under each address sit the apps that refreshed the subscription from it (name, version, platform, device model, when), so an operator sees who is behind an address, with HWID binding on or off; apps whose address has already left the connections list get a group of their own. The card also shows how long the user was active on each protocol over the chart's period: Xray counts bytes per user, not per protocol, so the measure is time. Statistics show which apps and platforms the users who refreshed in the period run.

**Device limits.** A user has two limits, set apart in the user card and in a tariff: **by IP**
and **by HWID**. Each is *Default* (the panel-wide value from *Settings → Subscriptions*),
*Unlimited* or a number. Extra devices bought on a tariff are added to both.

**By IP.** Caps how many distinct source addresses a user connects from at once, counted across
**every server** (master and nodes), not per server. Over the limit, the user is dropped from the
tunnels until they fall back under it. The panel default is 0 — no limit.

**The cut is not immediate.** The limit has to stay exceeded for two and a half minutes, a
little longer than the online window; the panel checks device limits every 30 seconds, so
the cut comes two and a half to three and a half minutes after the extra device appears.
That is because the two commonest ways to exceed it
are not sharing at all: a phone changing network abandons its old address while that address
keeps a fresh sighting until the window drops it, and a mobile carrier rotates the public
address inside its own pool with no user action whatsoever (one live account shows seven
addresses in a single `176.15.0.0/16` over a month). The only way to tell either from a
second device is to watch whether the old address keeps being used — which means not cutting
the user, because cutting is what stops the traffic being judged. So the limit waits, and an
abandoned address leaves the window on its own. Addresses in genuine simultaneous use are
all still there when the wait is over, and the cut lands as before.

*Settings → Subscriptions → Count devices by* → **HWID only** drops the address count
altogether — at the price of the only thing that caps how many places one link is used at
*once*, since HWID caps who may fetch the subscription, not who may connect. The default
counts both.

**By HWID.** Caps how many installs may fetch the subscription. Clients that follow the
subscription-header convention (Happ, v2RayTun) send a stable install id; the panel binds it to
the account on first fetch. Once the limit is full a NEW install is refused the subscription while
the bound ones keep updating — the check and the insert are one transaction, so two clients cannot
both take the last slot. *Unlimited* means up to 50. The devices are listed in the user card, in
the **client bot** (as separate *by IP* and *by HWID* lines when both apply), and **on the
subscription page**, where the owner can release one themselves instead of writing to support; an
idle device frees its slot after a configurable TTL, and rotating the subscription link releases
them all. Off by default (*Settings → Subscriptions*); once on, a client that sends **no** id gets
no subscription at all — a cap you can dodge by switching to a quieter app is not a cap — with a
switch to serve those clients anyway (limited by IP only).

**Speed limit.** A per-user cap in kbit/s, set by hand or by the tariff. Xray has no
per-user bandwidth limit, so it is enforced below it — the kernel's own scheduler (HTB),
keyed on the addresses that user is currently connected from, in both directions. That
means it covers every protocol at once, that everyone behind one NAT address shares a cap,
and that for Hysteria2 (whose congestion control ignores loss by design) hitting the cap
looks like packet loss rather than a smooth slowdown. Nodes shape their own traffic from
their own view of who is connected.

**Access groups** decide which connections a user gets: built-in lanes and custom inbounds are
ticked per server, a user with no group gets everything, a user in several groups gets the
union of their connections. The restriction is **server-side** — the account simply isn't
added to the forbidden Xray inbounds (rather than being hidden in the UI), so both the
subscription and a hand-crafted link only ever hand out what's allowed. Membership is editable
from both sides — in the user's card and in the group itself — and a user's groups are visible
in their card and in the list. A personal **speed cap** survives plan changes. Auto uses the
highest group cap, falling back to the tariff. A temporary throttle still applies.
A group saved with no connection ticked does not limit access —
a speed tier in one field. A group whose connections disappeared on their own (an inbound or a
node was deleted) still restricts its members rather than opening everything to them.

#### 📲 Subscriptions

`/<path>/<token>` — a base64 list plus a page with a QR code, deep links and import into
popular clients (auto-routing headers for Happ / INCY / Mihomo), with your own node names. The
link can be **reset** (token rotation) without changing UUIDs and passwords. An
**announcement** inside the client (Happ, v2RayTun) puts a short text right in the app. An
**encrypted link for Happ** (*Settings → Subscriptions*): the Happ button adds the subscription
through `happ://crypt4/…`, so the app never shows its address; the same link can be copied from
the user's card.

A **connect wizard** in 3 steps: the platform is detected, then that platform's app is downloaded
(Happ by default; the app is chosen per platform), then the subscription added with one tap. The
page's **app buttons** (*Settings → Subscriptions*) can be reordered, switched off and joined by your
own clients (name, platforms, an import link taking `{url}`, `{url_enc}` or `{url_b64}`); each app
carries its download links per platform, pre-filled for the built-in ones. Added to the home
screen, the page opens like an app. Inside Telegram it looks like part of it:
the header colour, the system Back button, haptic feedback. Terms show the price per day and the
saving.

A **Mini App** at a fixed address (random per install, shown in *Settings → Telegram*) — no token in the link: Telegram signs the
user's data, the panel finds their account and opens their page. The bot's menu button leads
here. With the address set in @BotFather (*Configure Mini App*), `t.me/<bot>?startapp=ref_…` and
`?startapp=<tag>` links carry an invitation and a source tag; a new user is registered on the
spot while sign-up is open.

**Variables in connection names.** A lane's or a custom inbound's name can carry
`{server}`, `{user}`, `{used}`, `{left}`, `{total}`, `{expire}` and `{days}`; the panel
expands them per user when it builds the subscription, so a client can show
"Amsterdam · 75 GB left" without the operator keeping one name per person. A name that places `{server}` itself replaces the automatic "server · lane"
prefix instead of being prefixed on top of it. Worth knowing before reaching for
`{left}` or `{days}`: a name that changes is a NEW server name to the client on every
subscription update, which resets whichever server the user had selected — the stable
one is `{server}`.

The page carries what the account holder needs and nothing they shouldn't hand out: the
**individual per-lane configs** card can be switched off, and with device binding on it lists **their own bound devices** with a
button to release one — so a full device roster is self-service rather than a support ticket.

**Profile templates** (*Settings → Subscriptions*) let you replace the generated
document for **mihomo/Clash, sing-box and Xray JSON** with your own — your DNS, your
groups, your rule set — with the panel's servers spliced in where you mark it
(`{{proxies}}`, `{{tags}}`, `{{group}}` for sing-box, `{{outbounds}}` and `{{remarks}}`
for Xray JSON, the familiar `# LEAVE THIS LINE!` markers for mihomo). The servers stay
the panel's to build, so a template cannot produce an entry a client rejects. It is
checked when you save, and if it ever fails at render time the panel serves the
generated profile instead — a client that cannot parse a profile drops every server in
it, so a broken one must never reach one. The generated sing-box profile targets
**sing-box 1.12 and later** (typed `type`/`server` DNS servers, server names resolved
through `route.default_domain_resolver`). A sing-box template using a field 1.13/1.14
no longer load (`dns.servers[].address`, a `dns`/`wireguard` outbound, inbound `sniff`,
`geosite`/`geoip` and the like) is refused on save, and one saved earlier is replaced
by the generated profile, with a line in the log.

**Response rules** change the subscription for matching clients: an ordered list of operator rules
matched against the request (User-Agent or an HWID header; contains, equals, prefix, regex). A rule
forces a format, gives or hides individual protocols (the built-in lanes, custom inbounds, VLESS
Encryption), or **blocks** the client (it is served the decoy). The first matching rule wins; no
match falls through to detection by User-Agent. The editor shows what a given client would get.

**Hiddify 5.5.5+** and **NyameBox 5.11.28+** get the link list instead of Clash, so NaiveProxy, AnyTLS, mieru (Hiddify) and TrustTunnel (NyameBox) reach them too.

**A traffic limit per server** (on the server card, next to its capacity) is what the
hosting sells you: a monthly or daily allowance in gigabytes. The month starts on the day the
hosting counts from (a month without that day starts on its last one). The panel counts what it
attributes to that server — slightly under what the hosting bills, which is the safe
side of a threshold — tells you once when the allowance runs out and once when the new
period starts, and can drop the server out of subscriptions in between. Never all of
them: if every server is over, they all keep serving.

**A server that stops answering** stays in the subscription by default: a node drops out briefly
on every update, and a client that refreshed in that minute would lose the server until its next
refresh. To hide such servers, and servers whose Xray is stopped, turn on *Settings →
Subscriptions → hide a server while it is offline*.

**A failed lane** — AmneziaWG, mieru, MTProto or a TURN relay that could not take its port — leaves the
subscription after two minutes and comes back as soon as it is up. The server retries it every
minute, and the admins are told when it goes and when it is back.

**Server order** (*Settings → Subscriptions*) decides which server a client sees first — and
whether a full one is shown at all. Every server carries a manual **weight** and a **capacity**
in users, set on its card under *Servers*. Three modes: manual (weight, then the list), **least
loaded** first (online users against capacity) and **random** — a new order on every refresh, so
clients that connect to the first server spread across all of them. A server marked *hide when full*
drops out of the subscription while it is at capacity — never the last one, since an empty
subscription strands every client. Load is counted per server from the same sightings that feed
the device limit, and the servers page shows the live number next to each capacity.

**DPI evasion on the client** (*Settings → Subscriptions*) is what the subscription tells the
app to do with the TLS handshake before a DPI box sees it — the server is untouched. For
Xray-core apps (Happ, v2rayNG, v2rayN, Streisand) there is an **Xray JSON** subscription format:
one full config per lane, derived from the very share link the panel already builds, with a
`freedom` outbound the proxy dials through that carries **fragment** (split the ClientHello:
`tlshello` / first packets, piece length, interval) and **noise** (random, string or base64
packets ahead of the data). It is served to those apps automatically once switched on, and is
always reachable through `?format=xray-json` or a response rule. For sing-box, **record fragment**
splits the ClientHello into several TLS records on top of the packet-level fragmentation set
under Connections.

**Maintenance mode** — one switch puts the public surfaces (subscription page, status page,
decoy) on a "temporarily unavailable" page while the panel, API, node sync and the tunnels
themselves keep running, so existing connections are untouched and the operator can still sign in.

#### 🧭 Routing and egress

**block / direct / WARP / Opera** categories with priority, **geosite/geoip** presets with
automatic database downloads, egress through **Cloudflare WARP** (WireGuard) and the free
**Opera VPN** with region selection. The WARP lane stands on **several Cloudflare endpoints
at once** — different address ranges and different UDP ports, health-probed, so a provider
that drops one range or one port costs the lane nothing. Its peers are written as addresses,
never hostnames: Xray resolves a WireGuard endpoint through its own DNS servers, and a lane
that depends on them dies silently wherever those are filtered. **Proxy lanes** are independent egresses, each with its
own upstreams and zone rules, balanced across whatever is alive (Observatory). An upstream is a
socks5/http proxy **or somebody else's VPN server**: a vless:// / trojan:// / ss:// / vmess:// /
hysteria2:// link, or a whole subscription (https://…, `happ://crypt…`, base64) — the panel
decrypts it and keeps re-reading it. When a lane cannot carry its traffic — every upstream
failing its probe, no upstream resolved at all, Opera's helper unreachable, WARP enabled with no
account — that traffic falls back to **direct** by default, so it keeps flowing, from the server's
own address. **"Never fall back to direct when a lane is down"** (per server, under the routing
order) drops it instead, for clients routed through a lane precisely so their traffic does not
leave from that address. Lanes switched off are not affected. A proxy list whose host fails a
refresh keeps the proxies it returned last time rather than emptying the lane — whether those still
work is the health probe's call, made against the proxies themselves.

**Cascades.** A lane's upstreams can be **our own servers** (the "Servers" source): users connect
to this server and reach the internet through the chosen ones. That is the entry for a country under
allow-lists, where a local server is reachable and one abroad is not. Each exit is reached over a
connection of your choice: VLESS-XHTTP-REALITY, VLESS-TCP-TLS or Hysteria2. The panel makes the
bridge's key itself, and the exit takes it from the entry's addresses only. Traffic is counted on
the entry and never leaves for the internet from its address. What each entry sent through an
exit is in Users → Statistics, under "Cascades". An exit cannot be switched off or
deleted while a cascade goes through it. Who gets the entry is up to the access groups.

**Lanes for groups.** A lane can be limited to the members of chosen access groups: its domains and
IPs then apply to their connections only, and a lane with neither takes all of their traffic at its
place in the order. One entry server can send tariff A through one exit and tariff B through
another, or send YouTube through a proxy for one group while everyone else goes direct.

**Config snapshots** (a *Snapshots* tab in the server settings) give an undo history for the
**whole server config** — protocols, ports, REALITY, routing, egress, DNS, decoy and inbounds:
save a restore point by hand, and roll back to it if an edit breaks something. A rollback
re-validates through `xray -test` and auto-snapshots the current state first (so it's itself
undoable), and it deliberately leaves the **certificate and domain** untouched, so an undo
never risks live access.

**External subscriptions** (a card on the *Servers* page) are the other side of the same
coin: another provider's servers, read from their subscription, **handed to your users** beside
your own. The source is a link, a `happ://crypt…` link or a pasted list; a link is re-read every
hour, every server switches on and off on its own, and who gets them is decided by the same
**access groups** as your own lanes. A subscription can be **relayed through your servers**
— any of them, each over the lanes you tick: users connect to your VLESS TCP-TLS or REALITY lane
(one config per server and lane for every partner server, named by a template with `{name}`, `{proto}`, `{server}` and the other name variables), the server carries the traffic on to
the partner, and speed caps, quotas, device limits and cut-off work as on your own lanes. A relayed
subscription has **its own routing**: rules send part of the traffic elsewhere (`geoip:ru` directly
from your server, a site through WARP or a lane), the rest goes to the partner, and your server can
**reach the partner through WARP or a cascade lane** when it cannot reach it directly. A
partner's **WireGuard** servers (`.conf` files or `wireguard://` links) are dialled by your server
only — a config is one device — and reach users as VLESS configs of yours. A
provider that requires **device binding** would refuse a caller that
does not identify one, so the panel presents a device: an id derived from the source — the same
on every read, so their side binds one slot rather than a new one per refresh — plus this build's
version and a plain user agent. Every one of those is an editable default, for the case the
other side expects particular values.

#### 🌐 Server network (multi-node)

A single panel manages the **master** and any number of remote **nodes**. A server is added
from the UI: copy **one command** for a clean Ubuntu box, or let the panel **log in over SSH**
and install the agent — with a live install log. **The node reaches out to the panel** itself
(outbound HTTPS long-poll), so the panel needs no access to the nodes, and moving the panel
doesn't detach them. Users, limits and plans roll out to every node; traffic and devices count
against **shared** limits, while statistics and the user card show **how much traffic went
through each server**, and statistics through each protocol as well. Each node also has a **traffic multiplier** — a coefficient that scales
how fast traffic through it spends a user's quota (2× on an expensive location, 0.5× on a promo
one); it bends only the quota, never the per-node byte statistics.

Every server is configured separately (protocols, egress, DNS, REALITY keys, domain and TLS,
geo databases, decoy). A node is **the same binary** in node mode: the panel generates its
config, a local `xray -test` with rollback guards against version mismatches, and updates run
from the UI with SHA256 verification. Each server keeps its own **log**: Xray, the helpers beside
it and what the panel did to that server, including when a node went silent and came back; the
panel's log holds only the panel's own events.

#### 💳 Plans and payments (optional)

**Plans**: price, duration, traffic and device limits; price 0 makes a free plan. A plan can
carry its own **traffic refill cycle** (daily / weekly / monthly / yearly) for tariffs like
"100 GB a month, paid for a year"; left blank, a paid plan's quota covers the whole term and
a free plan refills every term. There's a trial period, a free fallback plan for expired
users, renewals and user migration between plans. **Payment acceptance** — pick a provider:
**YooKassa**, **PayPalych**, **RioPay**, **RollyPay**, **SeverPay**, **Platega**, **PayPear**,
**AuraPay** (cards, SBP, ₽), **YooMoney** (a transfer to a personal wallet — no company or
contract), **CryptoBot** and **Heleket** (crypto), **Telegram Stars** (in the bot, the ₽ price
converted at your rate). The client pays in the
bot or on the subscription page, and the plan **activates itself**. A webhook confirms it
(signature verified), polling covers the case where the webhook never arrives; processing is
idempotent and the amount is checked against the order. **Manual payment** is a method of its
own beside them: switched on in *Payments → Payment acceptance*, it shows your own details — text
plus your picture, a QR code or a screenshot of the requisites — and an admin confirms the transfer.

- **Flexible plans** — a plan may sell extra devices (a price per device per period, up to a
  limit): chosen with the plan, kept and paid for at renewal, added mid-term for the days left.
  Traffic packs on top of the quota last until it next resets. A user can switch plans while one
  is active: to a dearer one — pay the difference for the days left, same end date; to a cheaper
  one — free, the days left are recounted at its price.
- **Balance** — top up in the bot and on the subscription page, pay for a plan in full or in
  part, **auto-renew** from the balance (can be turned off).
- **Promo codes** — a % or ₽ discount, subscription days, a balance credit; usage limit, expiry,
  limits to plans and to a first purchase.
- **Referrals** — a personal bot link; invitees' payments earn a % on the balance or days on
  the subscription.
- **Longer-term discounts** — a plan for several periods at once, cheaper, traffic refilled
  every period.
- **Renewal limits** (off by default) — renewal opens N days before the end, and a cap on
  the days paid ahead; per plan too.
- **Win-back** (off by default) — some days after a paid subscription ends, the user gets a
  personal one-use discount code in the bot, already applied to the next payment.
- **Exit survey** (off by default) — a day after a paid subscription ends, the bot
  asks the reason (price, quality, no longer needed, another service, something else in their
  words); the subscription page asks the same. Answers are in the funnel and the
  `user.churn_answer` webhook.
- **In the panel** — balance and history in the user card, who invited whom, promo code usage,
  top referrers, refunds to the balance, a sales funnel. A refund or chargeback made by the
  payment system is picked up by itself: the order leaves revenue and loses what it bought.
- **Source tags** — a bot link `t.me/<bot>?start=<tag>` marks where a user came from (an ad, a
  post, a partner); the funnel shows sign-ups, payments and revenue per tag. Own bots set it over the API.
- **Shared blacklist** (off by default) — Telegram accounts other VPN services banned for
  reselling, scanning, sharing or fraud ([BEDOLAGA-DEV/VPN-BLACKLIST](https://github.com/BEDOLAGA-DEV/VPN-BLACKLIST)
  or your own list): they cannot register in the bot; a registered one is marked in its card.
- **Suspicious activity** — trial farming from one address, one device on several accounts,
  self-invites, promo and payment bursts, failing cards, chargebacks; each row names the accounts.
- **Automatic messages** — the bot writes on its own when someone opened it and never registered,
  registered and never connected, took the trial and never paid, stopped using a live subscription,
  or let a paid term end; once per occurrence, after the delay you set, optionally with a personal
  discount code already applied to the next payment. Each rule shows how many it wrote to and how
  many of them paid within 30 days.
- **Callback journal** — every notification a payment system sent, with its body and what the
  panel did with it (credited, repeat, amount mismatch, no such order, failed the signature
  check); kept 30 days.

> [!WARNING]
> **Payment providers have not yet been verified against live accounts.** If you've connected
> one of them, please [open an issue](https://github.com/AppsGanin/rospanel/issues) and say
> whether it works (which provider, what worked, what broke). That's what lets verified
> providers be marked as such and the rest get fixed.

#### 👥 Access, roles and audit

**Roles** are permission sets the owner builds (*Admins → Roles*): per section — users,
groups, plans, servers, routing, settings, security — a "read" and a "write" box, plus separate
permissions for what is riskier than the rest: deleting and exporting users, payment provider
keys, broadcasts, webhooks, API keys, updates, logs and the panel journal. Without "write" a
section opens read-only; without "read" it is not in the menu. The webhooks permission includes
reading users and payments. Two roles ship built in: **administrator** (everything except the
panel journal) and **operator** (users, groups, statistics). The single **owner** holds every
permission and alone reaches what is stronger than any role: admins and roles, the Telegram bots
(the admin bot's chat receives sign-in alerts and can end any admin's sessions), backups, restore
and the factory reset, and full-access API keys. Permissions are checked server-side on every request, and a role edit applies to its
holders on their next request. An **API key** is given exact API methods, ticked by section —
REST and MCP then do exactly those, and no one can give a key more than they hold. A new admin
gets a temporary password that must be changed on first login. **Two-factor authentication** (TOTP): each admin turns it on for
themselves — a code from an authenticator app (Google Authenticator, Aegis, 1Password) on top
of the password, the secret encrypted in the database and never handed back out after setup;
for a lost phone, `rospanel totp reset <login>` on the server; a fuller **`rospanel rescue`**
resets a forgotten password, clears a second factor, or recreates an owner when no admin can
sign in at all. The two actions with no undo — **a factory reset and deleting a server** —
ask for the password and, from an admin who has one, a **fresh** code: the one that signed
them in is already spent, so a single shoulder-surfed code buys one action rather than all of
them. Each admin also sees their own **active sessions** in the account dialog —
browser and OS, the address it was last used from, when it signed in — and can end any one of
them or **sign out everywhere else** in one click; a session ended this way stops working on
its next request, and the panel log records who ended what. A sign-in from an address this
admin has not used before is **reported to Telegram** (the "Sign-in from a new address"
category in the bot settings): who, from where (IP, country, network), on which browser. Under
the message is a **"Not me"** button — it ends every session of that admin in one tap, leaving
only the password to change. The **user log** records what was
done to them and by whom (admin, API key, bot, the user themselves, the system) and survives
their deletion. The **panel log** (visible to the owner) covers logins and **failed attempts
with IPs**, second factors switched on and off, settings changes and backups; only successful
actions are written, request bodies never are. The panel log is **searchable** (free text over
action, target, administrator and IP) and filterable by category and date range, and the
current view **exports to CSV** in one click. Both logs are kept for a year.

#### 🤖 Integrations

**Admin bot** in Telegram: user management, plans, subscription QR codes, scheduled backups,
event notifications (signups, expirations, Xray failures, payments, certificates).

**Client bot**: self-signup, a personal menu with the subscription and statistics, plan
purchase — plus **personal notifications** to the user: subscription ending, traffic running
out, payment received.

**Support bot** — a third bot: a person writes to it in a DM and the conversation lands in your
forum group, **one topic per person**; you reply straight from there and the answer goes back
to them in the bot.

**Broadcasts** — nine audience slices (everyone, with and without an account, active, expired,
expiring soon, long-inactive, never connected) with an image and a button. Delivery is driven
by a recipient table, so an interrupted broadcast **resumes instead of restarting**, and nobody
gets the message twice.
A broadcast can wait for its date and time; its audience is read when it goes out.
Any slice can be narrowed to one access group ("active" users of the VIP group).

**Month in review** — on the 1st the admin bot sums up the month before: revenue, users, traffic,
server uptime and incidents.

**A new link by the user** — when allowed (*Settings → Subscriptions*, at most once an hour to once
every 30 days), the subscription page offers a fresh link for one that leaked; the old one stops
working at once. Moving the account to another Telegram from that page can be limited the same way
(*Settings → Telegram*).

**REST API** with named keys (`Authorization: Bearer`), **OpenAPI generated from the code** and
Swagger UI. It covers both halves of the panel: the users, plans, orders and servers you
operate, and the configuration behind them — settings, per-server routing and DNS, config
save-points with rollback. Administrators, API keys and the panel's secret path are
deliberately not exposed. **Webhooks** send HMAC-SHA256 signed events with retries. **Prometheus metrics**
at `/<api-path>/v1/metrics` behind the same key — users, traffic, throughput, host stats and
one series per node; a ready **Grafana dashboard** for them is
[docs/grafana/rospanel.json](docs/grafana/rospanel.json) (Dashboards → New → Import). An **MCP server** hands the same API to an AI assistant, with the tool
list generated from that OpenAPI document: paste `…/v1/mcp/<key>` into an assistant that takes
a URL and there is nothing to install anywhere. The key's methods decide which tools
the assistant gets: for a look-only assistant, tick "Read only". More in
[docs/api/](docs/api/).

**Sign-up from an external system** — `POST /v1/signup` registers a client by their id in the
external system (an e-mail, an account number) under the bot's rules: closed registration, the
invite code, moderation, a rate limit, one account and one trial per id. Tick the external
system's key for this method, not for creating users. A client who already has an account gets
the id through `PATCH /v1/users/{id}`. Your own bot signs up by `telegram_id`, under the built-in
bot's rules: one trial per Telegram, the shared blacklist, the Telegram linked at once.

**Your own subscription page** — `GET /v1/users/{id}/subscription` is the page as data: figures,
app imports, configs, devices, offers and the Telegram bind link (`tg_link`). Set
*Settings → Subscriptions → Your own subscription page* (`https://example.com/cabinet?sub={token}`)
and a browser opening a subscription link goes there; apps fetch the subscription as before.

**Connecting an assistant** takes one URL and no local install. Create a key in
*Settings → API* (ticking what it may do), take the base address from the same page, and paste:

```text
https://vpn.example.com/<api-path>/v1/mcp/<key>
```

The address is the credential — as secret as the key inside it, and dead the moment that key
is revoked. The assistant is offered only the tools the key allows.

**Status page** — an optional public page (*Settings → General*) showing which
servers are up and 90 days of uptime history. Names and availability only: no addresses, no
users, no traffic, and no page at all until you switch it on.
Incidents and planned maintenance are posted on it from the same screen — a title, a text, the servers
concerned, and a window for maintenance — and can go to every active subscriber through the bot.
Each keeps a course of short updates (investigating, identified, monitoring, a closing note), shows on
the subscription page while it is current or due within three days, and is managed over
`/v1/incidents` with `incident.*` webhooks. Maintenance can take its servers out of subscriptions for its window.
Once an entry is over, one button gives its hours back: added to the subscription of everyone whose
term was running when it began and who may use the servers it names, with a message in the bot.

#### 🧩 Plugins (beta)

Community code inside the panel: notifications, integrations, your own logic on the panel's
events and on a schedule. A plugin can add a payment method, fields and buttons on a user's
card, dashboard widgets, blocks on the subscription page, buttons and commands in the bot, and
have a say in sign-ups, device binding and prices, or restyle the subscription page — or replace it with your own, written from scratch. A plugin is one JavaScript file with a manifest; the panel runs it in
a WebAssembly sandbox with its own database and memory and time limits, so a broken plugin is
paused, not the panel. Before installing, the operator sees what it asks for — the panel API
permissions and the internet hosts — and can read its code; nothing beyond that is reachable.
*Settings → Plugins*, from a zip or a link. A plugin can also be made right there: a rule builder
("when this event comes and this holds, do that" — Telegram, Discord, HTTP, extend, tag) or a
code editor, with tests and a trial run in a sandbox. Authors get `rospanel plugin new | test | dev | pack` with no Node
needed; see [docs/plugins](docs/plugins/README.md) and [examples/plugins](examples/plugins).

#### 🌍 Language (RU / EN / 中文 / العربية / فارسی)

| Surface                   | Language comes from                                            |
| ------------------------- | -------------------------------------------------------------- |
| Panel                     | the admin's own pick (per browser), otherwise the browser's languages |
| Subscription page         | `Accept-Language`                                              |
| Client and support bots   | each person's Telegram language                                |
| Admin bot                 | a panel-wide setting (*Settings → Telegram*) |
| CLI                       | English                                                        |

#### 🎨 Branding and theme

Your own name and logo instead of "RosPanel" — in the panel and on the subscription page. Two
palettes — **light and dark**, each with its own accent, text, background and surface. The
panel, subscription page, status page and documents show the one the system uses; the panel's
top bar can pin one.

#### 🛡️ Abuse detection

The panel checks **destination IP addresses** from the Xray access log against a list of
malicious networks and records **matches only** — ordinary traffic is never stored. It exists
for exactly one purpose: when an abuse complaint arrives about the server's address, you can
tell whose traffic it was.

The list is **FireHOL level 1**: botnet command-and-control servers, attackers and spam
networks. A curated level with minimal false positives, without CDNs or shared hosting.
A second list, **NetAPI honeypot**: addresses that attacked its sensors in the last
48 hours, refreshed hourly. It is fresher but not curated like level 1, so it has its own switch in the settings.
Alongside it there's **your own list** (IP/CIDR), which is checked first. Matches show up in
the statistics and in the user's card, attributed to the **server** the traffic left from; when
the daily threshold is exceeded a Telegram notification goes out. Categories, the custom list,
the threshold and updates live in *Settings → Blocklists*.

The alert is not the only response. The same tab configures **automatic measures** — a ladder
of three steps, each with its own matches-per-day threshold (0 switches the step off): **warn**
the user through their Telegram bot (once a day), **cap their speed** to a given value, **switch
access off**. The cap and the switch-off hold for a set time (an hour to 30 days), after which
the panel restores the previous speed or switches access back on by itself and tells the user;
the user and the operator hear about every step, and every step lands in the journal. Enabling
the user or changing their speed by hand overrules the measure — the operator's decision is not
"lifted" by the panel later. Node traffic counts too: matches are tallied on the master, and
speed caps and the user set reach the nodes through the usual sync.

Checks run against addresses, not domains, and that isn't a simplification. Modern clients
resolve DNS outside the tunnel and encrypt SNI (ECH), so all that reaches the server is a bare
IP.

Matches are kept for **30 days** — enough to handle a complaint.

**Where clients may connect from** (*Settings → General*). A country rule — only these
countries, or everywhere except these — checked against what the panel already records for every
connection, on the master and on every node, so the rule covers every protocol including the
ones Xray does not carry. **The address is dropped, not the account**: the offender's IP goes
into an nftables set on every server (with a length the operator sets, self-expiring), while the
account keeps working from wherever the policy does allow. Enforcement is off until switched on —
until then a violation is only recorded, in the user's journal and in a list the operator can
read before letting the rule cut anything, and any block can be lifted by hand. An address the
geo table cannot place is never refused: that table is incomplete, and cutting real users off a
working service is the one failure this must not have.

**Trusted addresses** (*Settings → General → Protection & resilience*) are IPs and networks the panel never
blocks on its own: not for guessing the SOCKS/HTTP password, not for scanning the panel, not
under the source policy (a policy refusal is only recorded for them). For an office or your own
server behind a shared address; blocks already in place on them are lifted on save.

**Address ban** (*user card → Devices (IP)*) — the IP is dropped at the firewall of the master and
every node until unbanned. Every block, manual or automatic, with unban — in *Users → Statistics*.

#### 🧰 Operations and security

**Tunnel keys per device** — a user can hold several keys for AmneziaWG, WireGuard and TURN, one per device, up to the HWID device limit: two devices on one key knock each other off. A client that sends an HWID gets its own key on its first fetch; on the subscription page the owner picks, adds and deletes keys; the user card lists them.

**Server monitoring** (*server card → chart, or a server on the dashboard*) — CPU, RAM, disk, network in and out, users online and availability of every server, master included, over 24 hours, 7 or 30 days, plus an outage log with start and duration. Sampled once a minute.

**Diagnostics** in one click: the Xray process, the AmneziaWG tunnel, config application, TLS expiry, disk space, geo
database freshness, egress health — every check with a hint. A separate **connection self-test**
connects to each protocol as a real client and confirms traffic actually goes out — catching
credential, TLS or ALPN drift before a user does. **Backup / restore** and reset are available
from the panel and the CLI. Restoring from the panel asks for your password and, with 2FA on, a
fresh code — and when the **backup's** owner or admins had 2FA, a code from that backup's
authenticator too, including in the first-run wizard, so a backup of a 2FA-protected panel cannot
be restored by someone who has the file but not the authenticator.

**Reachability from other countries**: a TCP ping to each server's main port from
[Globalping](https://globalping.io) probes in the countries you pick (Russia, China, Iran, …) — from
the server's card or on a schedule. A country that fails two rounds in a row sends the admins a
Telegram notice, and so does its return.

**Alert rules** (*Servers → Alerts*): a threshold on a server's CPU, memory, disk, network speed or
users online — for every server or one, held for as long as you set. A rule that fires sends the
admins a Telegram notice and the `alert.fired` webhook; the all-clear follows with the peak and how long it
lasted. The history is kept 30 days.

**Updates** in one command: the panel verifies SHA256, runs the binary dry, takes a backup and
only then replaces itself, keeping the previous version next to it. **Auto-update** on a
schedule (*Settings → General*): the panel installs a new release by itself and sends the
servers after it (systemd install; Docker updates with its image); the admin bot says what it did. **"What's new"** in the
profile menu shows the release history built into the binary itself, with the running version
marked. The Xray core is pinned to
an exact release, and a panel update carries it: on the next start the panel and every node
compare the Xray they have with the pinned one and replace it if it differs — checksum first,
and a box that can't reach GitHub keeps the release it already runs. The supervisor restarts
Xray if it crashes. A **watchdog** covers the harder case a crash
handler can't see — a process that stays alive but stops serving: it probes Xray's API and, if
it goes unresponsive for several checks in a row, restarts it (with a cooldown against restart
storms) and alerts the operator. Runs on the master and every node.

The subscription page's own actions (cancel a plan, pay, release a device) are accepted only
from that page: the token in the link proves the account, not who is asking, so a leaked link
cannot be acted on by somebody else's site.

**Secrets in the database are encrypted** (AES-GCM). Session tokens and API keys are stored as
hashes only — even with table access you can't reuse someone's session. On a key change the
panel re-wraps everything it keeps closed: user passwords and keys, node keys (REALITY, WARP,
AmneziaWG), webhook secrets, custom-inbound keys, system-proxy passwords, admin second factors,
payment-provider configs and plugin settings. Payment confirmation
and admin management require **re-entering the password**. Outbound requests are protected
against SSRF, brute force on inbounds is banned via nftables (a timed set entry the kernel
expires on its own), and the number of connections per IP is limited via nftables.

---

## 🛠️ CLI

```text
rospanel                     run the panel (usually via systemd)
rospanel install             install the systemd service and start it (root)
rospanel uninstall [-y]      remove the service (data is kept)
rospanel start|stop|restart  service control
rospanel status              service status
rospanel update [-y]         update to the latest GitHub release
rospanel backup [file]       .tar.gz snapshot (DB + encryption key + certificates + Xray config)
rospanel restore [-y] <file> restore from a snapshot (applied on start)
rospanel host [-y] [domain|IP] show/change the address (reissues TLS)
rospanel path                show the panel URL and check secrets.key / the DB
rospanel totp reset <login>  remove an admin's two-factor auth (lost phone); bare totp lists
rospanel rescue <sub>        regain locked-out access: list | password | unlock | owner
rospanel reset [-y]          factory reset (wipes the DB)
rospanel plugin <sub>        plugin author tools: new, validate, pack, test, dev
rospanel version             version
rospanel help                full help
```

Destructive commands (`reset`, `restore`, `host`, `uninstall`) ask for confirmation; the `-y`
flag skips it.

### Node mode

The same binary can run as a panel-managed node. The `install` command is generated by the
"Add node" dialog in the panel — you normally never type it by hand.

```text
rospanel node install --join '<url>'   join the panel and install the service (root)
rospanel node run                       node agent (systemd entry point)
rospanel node set-panel <url>           point the node at a new panel address
rospanel node status                    local node status
rospanel node uninstall [-y]            remove the node service (data is kept)
```

`--join` comes from the add-node dialog; the token in it is single-use and lives for 24 hours.
For the full walkthrough see [🌐 Adding a node](#-adding-a-node).

---

## 🧱 Architecture

The single source of truth is **SQLite**; the Xray config is always generated from it and
applied by the supervisor. The web panel is embedded in the binary.

**Stack:** Go 1.26 · Xray-core · SQLite (modernc, CGO-free) · React + Vite + Tailwind.

---

## ⚠️ Disclaimer

The software is provided "as is", without warranties of any kind.

**The project is intended for educational and research use:** studying network protocols, TLS
and proxy technologies, **CTF** and network security lab work, **authorized** penetration
testing, and managing **your own** infrastructure. The project is **not intended** for
circumventing lawful restrictions or for any other unlawful activity; the masquerading
mechanisms exist to study the technology and to test service resilience within sanctioned
testing.

Responsibility for installing, configuring and operating the software, and for complying with
the laws of your jurisdiction, lies with the **server operator**. The authors and contributors
are not responsible for how third parties use the project.

---

## 💻 Development

```bash
# frontend (after changes in web/)
npm --prefix web install
npm --prefix web run build      # → web/dist (embedded into the binary)

# binary
go build -o rospanel ./cmd/rospanel
./rospanel
```

**Localisation.** The panel's dictionaries are `web/src/i18n/{ru,en,zh,ar,fa}.ts`, typed against
`ru.ts`: a key missing from one is a build error, not a silent fallback. What Go renders itself —
the bots and the subscription page — lives in `internal/i18n/`; the backend hands the panel a key
plus arguments and never rendered prose. Another language is one more dictionary on each side.

Useful environment variables (all optional): `ROSPANEL_DATA` (data directory),
`ROSPANEL_ADMIN_ADDR` (the panel's loopback address, `127.0.0.1:8080` by default), `XRAY_BIN`,
`ROSPANEL_HOST`, `ROSPANEL_ACME_EMAIL`, `GOMEMLIMIT`. Without `GOMEMLIMIT` the panel keeps its Go
heap under a soft limit of half the machine's memory (a quarter on a node), or of the cgroup limit
when that is lower; the boot log shows the figure.

**Host firewall.** With ufw, firewalld or a dropping iptables INPUT/FORWARD on the server, the
panel (and each node) opens the ports of its running lanes there and lets the AmneziaWG tunnel
through FORWARD — in its own `ROSPANEL-IN`/`ROSPANEL-FWD` chains, or as runtime firewalld rules —
and takes them back when a lane is switched off. `ROSPANEL_HOSTFW=off` turns this off.

Flood protection (nftables limits on public TCP ports, see "Operations") is configured through
the environment too — handy when a whole office or a CGNAT carrier sits behind one IP and
clients hit the defaults:

| Variable | What it does |
| --- | --- |
| `ROSPANEL_CONNLIMIT=off` | Disables the limits entirely (nftables rules are removed) |
| `ROSPANEL_CONNLIMIT_MAX` | Maximum concurrent TCP connections from a single IP |
| `ROSPANEL_CONNLIMIT_RATE` | Maximum new connections per second from a single IP |

The current state is visible in **Dashboard → Management → Diagnostics**: if nftables isn't
installed or the panel isn't running as root, the rules silently won't apply — diagnostics will
say so.

PRs and issues are welcome. Commits follow
[Conventional Commits](https://www.conventionalcommits.org/): release-please uses them to cut
releases and publish the binary and the Docker image to GHCR.

---

## 💝 Support the project

RosPanel is developed in spare time and distributed for free. If the panel turned out to be
useful, the easiest way to support it is
**[DonationAlerts](https://dalink.to/dmitryapp)** or
**[Boosty](https://boosty.to/githubapps)** (RU cards, one-off or recurring). Thank you! 🙏


<b>Crypto</b>


**USDT.** Pick a network and copy the address **carefully** — the sender's and the receiver's
network must match. Send **USDT** only, and only on the network listed: a transfer on the wrong
network cannot be recovered. The cheapest fees are on **TRON (TRC20)** and **TON**.

| Network          | Token | Address                                            |
| ---------------- | ----- | -------------------------------------------------- |
| TRC20 (Tron)     | USDT  | `TJwyrPVEZVZ1YrcmDiZTyFjLo3Q2DmEGzs`               |
| ERC20 (Ethereum) | USDT  | `0xf9d663146ce902da91911b214c71cc73a5269d1d`       |
| Solana           | USDT  | `2qAZRTbaUMTfYuZbD1dCYHjkYgxkw4dUYE9XY3JhC2Cs`     |
| TON              | USDT  | `UQDoat731MLYuIw8ayL3Vhhw7zTBbLvRaQFmDvab--CNNI7e` |

**Bybit.** If you're on Bybit too — transfer to UID `136462734`: instant and free.

**Can't support financially?** You can still help — rent servers through the referral links in
[Where to get a server](#️-where-to-get-a-server). It costs you nothing and helps the project.

---

## 📄 License

[GNU Affero General Public License v3.0](LICENSE) (AGPL-3.0).

The project is free to use, modify and self-host. If you provide network access to a modified
version of the panel (including as a service), you must release the source of your changes
under the same terms.
