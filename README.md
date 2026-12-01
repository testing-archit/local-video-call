# Local video call

A minimal one-to-one video call over WebRTC. Video and audio flow peer-to-peer. The only server is a ~20-line WebSocket relay that passes offers, answers and ICE candidates between the two browsers.

```
browser A ──offer/answer/ICE──> ws://localhost:3000 <──offer/answer/ICE── browser B
browser A <══════════════ media (WebRTC, peer-to-peer) ═══════════════> browser B
```

## Run it

```bash
cd local-video-call
npm install
node server/signalingServer.js       # signaling on ws://localhost:3000
```

Then open `public/index.html` in two browser tabs or windows and allow camera access.
