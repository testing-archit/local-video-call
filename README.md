# Video Call

Group video calls in the browser for up to 10 people per room, with screen sharing. One Go binary serves the web page, does the signaling, and forwards the media. It is built on [Pion](https://github.com/pion/webrtc).

**Live:** https://call.architgupta.tech

## Features

- Rooms you join by name or with an invite link (`?room=standup`). No accounts.
- Mute, camera on/off (the camera light really goes off), screen sharing, keyboard shortcuts (`M`, `V`).
- A lobby with a camera preview before you join.
- Bitrate adapts to the size of the call, so bigger rooms stay usable on ordinary connections.
- Works on desktop and mobile browsers (Chrome, Edge, Firefox, Safari).

## Architecture

```
                         ┌───────────────────── videocall (Go) ─────────────────────┐
 browser ──HTTPS/WSS──▶  │  page (embedded)   signaling (/ws)   SFU (Pion WebRTC)   │
    ▲                    └───────────────────────────────────────────▲──────────────┘
    └──────────────── media: SRTP over UDP 50000 (TCP 50000 fallback) ┘
```

The server is an **SFU (selective forwarding unit)**. Each participant uploads their microphone, camera and screen **once** to the server. The server forwards those packets, untouched, to everyone else in the room. Compared with the alternatives:

| | Mesh (peer-to-peer) | **SFU (this)** | MCU |
|---|---|---|---|
| Upload per person | one stream per other participant | **one** | one |
| Server CPU | none | **tiny (no decoding)** | heavy (decode, mix, re-encode) |
| Practical size | 3–4 people | **10+ people** | large, at high cost |

Design choices:

- **The server always makes the offer.** Each offer tells the browser which slots (`mids`) to send its mic, camera and screen on. Because the browser never has to start a negotiation, both sides can't send offers at the same time and collide ("glare").
- **One media port.** Every call shares UDP 50000 through Pion's ICE mux, with a TCP listener on the same port for networks that block UDP. The firewall needs one rule, and no TURN server is needed because the server has a public IP.
- **VP8 and Opus only.** Every browser can send and decode them, so a forwarded stream always plays without transcoding.
- **Keyframe relay.** When a viewer joins or loses packets, its keyframe request (PLI) is passed to the publisher, rate-limited, so video recovers quickly.
- **Screen sharing reuses its slot.** Stopping and restarting a share needs no renegotiation.

```
cmd/videocall/       entry point: config from env, HTTP server, graceful shutdown
internal/sfu/        rooms, peers, negotiation, packet forwarding (Pion)
internal/server/     HTTP routes, WebSocket signaling, input cleaning, security headers
web/static/          the browser app (plain ES modules, no build step), embedded in the binary
deploy/              production compose file
```

### Signaling protocol

JSON messages over `/ws?room=<room>&name=<name>`:

| Direction | Type | Purpose |
|---|---|---|
| server → client | `welcome` | your id and who is already in the room |
| server → client | `offer` | SDP, plus `mids` for where to send mic/cam/screen |
| client → server | `answer`, `candidate` | complete the negotiation |
| client → server | `state`, `screen-start`, `screen-stop` | mic/camera/screen status |
| server → client | `participant-joined` / `-updated` / `-left` | room changes |

A full room closes the socket with code `4000`, and the server-wide room limit with `4001`.

## Run locally

Needs Go 1.26+.

```bash
go run ./cmd/videocall
# open http://localhost:8080 in two or more tabs
```

Browsers only allow camera access on `localhost` or over HTTPS. To test from a phone on the same Wi-Fi (iPhones have no way around this), serve HTTPS with a self-signed certificate for your machine's IP:

```bash
IP=$(ipconfig getifaddr en0)   # macOS; on Linux: hostname -I | cut -d' ' -f1
mkdir -p certs && openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
  -keyout certs/key.pem -out certs/cert.pem -subj "/CN=videocall-local" -addext "subjectAltName=IP:$IP"
TLS_CERT=certs/cert.pem TLS_KEY=certs/key.pem go run ./cmd/videocall
# on the phone: https://$IP:8080, then accept the certificate warning once
```

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `:8080` | HTTP listen address |
| `RTC_PORT` | `50000` | UDP and TCP port for all media |
| `PUBLIC_IP` | (none) | Address advertised to browsers. Required on cloud VMs and in containers |
| `MAX_PEERS` | `10` | People per room |
| `MAX_ROOMS` | `50` | Rooms at once |
| `LOG_LEVEL` | `info` | `debug` for connection-state logs |
| `TLS_CERT`, `TLS_KEY` | (none) | Serve HTTPS directly, for phones on your local network |

```bash
go test -race ./...   # unit tests
```

## Deploy

CI (`.github/workflows/ci.yml`) runs the tests on every push. On `main` it also builds a `linux/amd64` image and pushes it to `ghcr.io/testing-archit/local-video-call`. On the server, Watchtower pulls the new image and restarts the container.

Server setup (done once on `tiffin-relay`):

1. DNS: `call.architgupta.tech  A  34.14.150.148`.
2. Firewall: allow UDP and TCP 50000 to the VM (network tag `videocall-media`).
3. `/srv/videocall/compose.yaml` (from `deploy/`) and `.env` with `PUBLIC_IP=34.14.150.148`, then `docker compose up -d`.
4. Caddy site block:
   ```
   call.architgupta.tech {
   	encode zstd gzip
   	reverse_proxy videocall:8080
   }
   ```

`GET /healthz` returns `{"rooms":N,"peers":N}`.
