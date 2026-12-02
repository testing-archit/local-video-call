# Local video call

A minimal one-to-one video call over WebRTC. Video and audio go directly between the two browsers. The Node server only serves the page and relays offers, answers and ICE candidates between the two people in a room.

```
browser A ──offer/answer/ICE──> server (/ws?room=…) <──offer/answer/ICE── browser B
browser A <══════════════ media (WebRTC, peer-to-peer) ══════════════════> browser B
```

## Run it

```bash
npm install
npm start            # http://localhost:3000
```

Open http://localhost:3000 in two tabs (or two browsers), use the same room name in both, and press **Join**. The page link includes the room (`?room=…`), so you can share it.

Settings come from environment variables: `PORT` (default `3000`) and `HOST` (default `0.0.0.0`).

## Using it across devices

Browsers only give a page camera access when it is served over **HTTPS** or from `localhost`. A phone opening `http://192.168.x.x:3000` will load the page but can't use its camera. To call between devices, put the server behind a reverse proxy that handles HTTPS (Caddy, nginx and so on) and forward both normal requests and the `/ws` WebSocket to it.

The page uses Google's public STUN server, which is enough for most home and office networks. Two devices behind strict NATs (some mobile carriers, some corporate networks) also need a TURN server.

## How it works

- `server/signalingServer.js`: serves `public/`, plus a WebSocket at `/ws`. A room holds at most two people. When the second person joins, the first one gets `peer-joined` and sends the offer. Only `offer`, `answer` and `candidate` messages are relayed. Each person is told `peer-left` when the other leaves.
- `public/script.js`: gets the camera, joins the room and runs the WebRTC handshake. It handles messages one at a time and holds ICE candidates until the remote description is set. It also has mute, camera and leave controls.
