// Serves the page in public/ and relays WebRTC signaling between the two peers in a room.
// Media never touches this server; it only passes offers, answers and ICE candidates.

const http = require('http');
const fs = require('fs');
const path = require('path');
const { WebSocketServer, WebSocket } = require('ws');

const PORT = Number(process.env.PORT) || 3000;
const HOST = process.env.HOST || '0.0.0.0';
const PUBLIC_DIR = path.join(__dirname, '..', 'public');
const MAX_PEERS = 2;
const MAX_MESSAGE_BYTES = 64 * 1024;
const RELAYED_TYPES = new Set(['offer', 'answer', 'candidate']);

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.ico': 'image/x-icon',
};

const server = http.createServer((req, res) => {
  if (req.method !== 'GET' && req.method !== 'HEAD') {
    res.writeHead(405).end();
    return;
  }

  const { pathname } = new URL(req.url, 'http://localhost');
  if (pathname === '/healthz') {
    res.writeHead(200, { 'Content-Type': 'text/plain' }).end('ok');
    return;
  }

  const file = path.normalize(path.join(PUBLIC_DIR, pathname === '/' ? 'index.html' : pathname));
  if (!file.startsWith(PUBLIC_DIR + path.sep)) {
    res.writeHead(403).end();
    return;
  }

  fs.readFile(file, (err, data) => {
    if (err) {
      res.writeHead(404, { 'Content-Type': 'text/plain' }).end('Not found');
      return;
    }
    res.writeHead(200, {
      'Content-Type': MIME[path.extname(file)] || 'application/octet-stream',
      'Cache-Control': 'no-cache',
    });
    res.end(req.method === 'HEAD' ? undefined : data);
  });
});

// room name -> Set of sockets (at most MAX_PEERS)
const rooms = new Map();
const wss = new WebSocketServer({ server, path: '/ws', maxPayload: MAX_MESSAGE_BYTES });

function send(socket, message) {
  if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message));
}

wss.on('connection', (socket, req) => {
  const roomName = (new URL(req.url, 'http://localhost').searchParams.get('room') || 'lobby').slice(0, 64);
  const room = rooms.get(roomName) || new Set();

  if (room.size >= MAX_PEERS) {
    send(socket, { type: 'full' });
    socket.close(4000, 'Room is full');
    return;
  }

  room.add(socket);
  rooms.set(roomName, room);
  console.log(`[${roomName}] peer joined (${room.size}/${MAX_PEERS})`);

  // The newcomer waits; whoever was already here makes the offer.
  send(socket, { type: 'joined', peers: room.size });
  for (const peer of room) if (peer !== socket) send(peer, { type: 'peer-joined' });

  socket.on('message', (data, isBinary) => {
    if (isBinary) return;
    let message;
    try {
      message = JSON.parse(data.toString());
    } catch {
      return;
    }
    if (!message || !RELAYED_TYPES.has(message.type)) return;
    for (const peer of room) if (peer !== socket) send(peer, message);
  });

  socket.on('close', () => {
    room.delete(socket);
    if (room.size === 0) rooms.delete(roomName);
    else for (const peer of room) send(peer, { type: 'peer-left' });
    console.log(`[${roomName}] peer left (${room.size}/${MAX_PEERS})`);
  });
});

server.listen(PORT, HOST, () => {
  console.log(`Open http://localhost:${PORT} (signaling at ws://localhost:${PORT}/ws)`);
});
