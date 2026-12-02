// Group video call client.
//
// One RTCPeerConnection to the server (an SFU). The server always makes the offers; each
// offer says, in `mids`, which transceivers to send the microphone, camera and screen on.
// Everyone else's media arrives as extra tracks whose stream id is their participant id
// (or "<id>~screen" for a shared screen).

const $ = (id) => document.getElementById(id);

const ui = {
  lobby: $('lobby'), call: $('call'),
  preview: $('preview'), previewOff: $('previewOff'),
  lobbyMic: $('lobbyMic'), lobbyCam: $('lobbyCam'),
  form: $('joinForm'), name: $('name'), room: $('room'), join: $('join'), lobbyStatus: $('lobbyStatus'),
  roomName: $('roomName'), peopleCount: $('peopleCount'), callStatus: $('callStatus'),
  grid: $('grid'), tileTemplate: $('tileTemplate'),
  micBtn: $('micBtn'), camBtn: $('camBtn'), screenBtn: $('screenBtn'), inviteBtn: $('inviteBtn'), leaveBtn: $('leaveBtn'),
  toast: $('toast'),
};

const CLOSE_MESSAGES = {
  4000: 'That room is full. Try another room name.',
  4001: 'The server is busy right now. Try again in a minute.',
};

const state = {
  // Local media. A null track means that source is off.
  mic: null, cam: null, screen: null,
  micOn: true, camOn: true,
  localStream: new MediaStream(),

  ws: null, pc: null, selfId: null, room: '', name: '',
  mids: {},                 // source -> mid, from the latest offer
  participants: new Map(),  // id -> {id, name, mic, cam, screen}
  streams: new Map(),       // stream id -> MediaStream
  tiles: new Map(),         // tile key -> element
  queue: Promise.resolve(), // signaling messages run one at a time
  leaving: false,
};

const storage = {
  get(key) { try { return localStorage.getItem(key); } catch { return null; } },
  set(key, value) { try { localStorage.setItem(key, value); } catch { /* private mode */ } },
};

// ---------- Local media ----------

const AUDIO = { echoCancellation: true, noiseSuppression: true, autoGainControl: true };
const VIDEO = { width: { ideal: 1280 }, height: { ideal: 720 }, frameRate: { ideal: 30, max: 30 } };

// Turns a getUserMedia failure into something a person can act on.
function mediaError(err, what) {
  if (!window.isSecureContext || !navigator.mediaDevices?.getUserMedia) {
    return `${what} needs a secure page. Open this site over https:// (or on localhost).`;
  }
  switch (err?.name) {
    case 'NotAllowedError':
      return `${what} is blocked. Allow it in the browser's site settings (on iPhone: Settings › Safari › Camera/Microphone), then reload.`;
    case 'NotFoundError':
      return `No ${what.toLowerCase()} found on this device.`;
    case 'NotReadableError':
      return `${what} is in use by another app. Close it and try again.`;
    default:
      return `${what} unavailable${err?.message ? `: ${err.message}` : ''}.`;
  }
}

async function getTrack(kind) {
  const stream = await navigator.mediaDevices.getUserMedia(kind === 'audio' ? { audio: AUDIO } : { video: VIDEO });
  return stream.getTracks()[0];
}

async function startLocalMedia() {
  if (!navigator.mediaDevices?.getUserMedia) {
    ui.lobbyStatus.textContent = mediaError(null, 'Camera and microphone access');
    state.micOn = state.camOn = false;
    renderLocalControls();
    return;
  }
  try {
    const stream = await navigator.mediaDevices.getUserMedia({ audio: AUDIO, video: VIDEO });
    state.mic = stream.getAudioTracks()[0] || null;
    state.cam = stream.getVideoTracks()[0] || null;
  } catch (err) {
    // Fall back to whatever works on its own.
    let lastErr = err;
    state.mic = await getTrack('audio').catch((e) => { lastErr = e; return null; });
    state.cam = await getTrack('video').catch((e) => { lastErr = e; return null; });
    if (!state.mic && !state.cam) ui.lobbyStatus.textContent = `${mediaError(lastErr, 'Camera and microphone access')} You can still join and watch.`;
  }
  state.micOn = !!state.mic;
  state.camOn = !!state.cam;
  updateLocalStream();
  renderLocalControls();
}

function updateLocalStream() {
  for (const t of state.localStream.getTracks()) state.localStream.removeTrack(t);
  if (state.cam) state.localStream.addTrack(state.cam);
  ui.preview.srcObject = state.localStream;
  ui.previewOff.hidden = !!state.cam;
}

async function setMic(on) {
  if (on && !state.mic) {
    try { state.mic = await getTrack('audio'); } catch (err) { toast(mediaError(err, 'Microphone')); return; }
    await attach('mic', state.mic);
  }
  if (state.mic) state.mic.enabled = on;
  state.micOn = on && !!state.mic;
  renderLocalControls();
  sendState();
  render();
}

async function setCam(on) {
  if (on) {
    if (!state.cam) {
      try { state.cam = await getTrack('video'); } catch (err) { toast(mediaError(err, 'Camera')); return; }
    }
  } else if (state.cam) {
    // Stop the track so the camera light goes off; the sender keeps its slot.
    state.cam.stop();
    state.cam = null;
  }
  state.camOn = !!state.cam;
  await attach('cam', state.cam);
  updateLocalStream();
  renderLocalControls();
  sendState();
  render();
}

async function toggleScreen() {
  if (state.screen) return stopScreen();
  let track;
  try {
    const stream = await navigator.mediaDevices.getDisplayMedia({ video: { frameRate: { ideal: 15, max: 30 } }, audio: false });
    track = stream.getVideoTracks()[0];
  } catch {
    return; // picker cancelled
  }
  track.contentHint = 'detail';
  track.addEventListener('ended', stopScreen);
  state.screen = track;
  // The first share makes the server add a screen transceiver and send a new offer,
  // which attaches this track. Later shares reuse that transceiver straight away.
  await attach('screen', track);
  send({ type: 'screen-start' });
  renderLocalControls();
  render();
}

function stopScreen() {
  if (!state.screen) return;
  state.screen.stop();
  state.screen = null;
  attach('screen', null);
  send({ type: 'screen-stop' });
  renderLocalControls();
  render();
}

function renderLocalControls() {
  for (const btn of [ui.lobbyMic, ui.micBtn]) {
    btn.classList.toggle('off', !state.micOn);
    btn.title = state.micOn ? 'Mute (M)' : 'Unmute (M)';
  }
  for (const btn of [ui.lobbyCam, ui.camBtn]) {
    btn.classList.toggle('off', !state.camOn);
    btn.title = state.camOn ? 'Turn camera off (V)' : 'Turn camera on (V)';
  }
  ui.screenBtn.setAttribute('aria-pressed', String(!!state.screen));
  ui.screenBtn.title = state.screen ? 'Stop sharing' : 'Share screen';
}

// ---------- Joining and leaving ----------

function join(event) {
  event.preventDefault();
  state.name = ui.name.value.trim() || 'Guest';
  state.room = cleanRoom(ui.room.value);
  ui.room.value = state.room;
  storage.set('name', state.name);
  history.replaceState(null, '', `?room=${encodeURIComponent(state.room)}`);

  ui.join.disabled = true;
  ui.lobbyStatus.textContent = 'Connecting…';
  state.leaving = false;

  const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
  const query = new URLSearchParams({ room: state.room, name: state.name });
  const ws = new WebSocket(`${scheme}://${location.host}/ws?${query}`);
  state.ws = ws;

  ws.onmessage = (event) => {
    const msg = JSON.parse(event.data);
    state.queue = state.queue.then(() => handle(msg)).catch((err) => {
      console.error('signaling', err);
      setCallStatus(`Error: ${err.message}`);
    });
  };
  ws.onclose = (event) => {
    if (state.ws !== ws) return;
    const reason = state.leaving ? '' : (CLOSE_MESSAGES[event.code] || 'Disconnected from the server.');
    endCall(reason);
  };
}

function leave() {
  state.leaving = true;
  state.ws?.close(1000);
  endCall('');
}

function endCall(reason) {
  stopScreen();
  state.pc?.close();
  state.pc = null;
  state.ws = null;
  state.selfId = null;
  state.mids = {};
  state.participants.clear();
  state.streams.clear();
  for (const el of state.tiles.values()) el.remove();
  state.tiles.clear();

  ui.call.hidden = true;
  ui.lobby.hidden = false;
  ui.join.disabled = false;
  ui.lobbyStatus.textContent = reason;
  document.title = 'Video Call';
}

function showCall() {
  ui.lobby.hidden = true;
  ui.call.hidden = false;
  ui.roomName.textContent = state.room;
  document.title = `${state.room} · Video Call`;
  setCallStatus('Connecting…');
  render();
}

// ---------- Signaling ----------

function send(msg) {
  if (state.ws?.readyState === WebSocket.OPEN) state.ws.send(JSON.stringify(msg));
}

function sendState() {
  send({ type: 'state', mic: state.micOn, cam: state.camOn });
}

async function handle(msg) {
  switch (msg.type) {
    case 'welcome':
      state.selfId = msg.self.id;
      for (const p of msg.participants || []) state.participants.set(p.id, p);
      sendState();
      if (state.screen) send({ type: 'screen-start' });
      showCall();
      break;

    case 'offer':
      await handleOffer(msg);
      break;

    case 'participant-joined':
    case 'participant-updated':
      state.participants.set(msg.participant.id, msg.participant);
      if (msg.type === 'participant-joined') toast(`${msg.participant.name} joined`);
      applyEncodings();
      render();
      break;

    case 'participant-left': {
      const p = state.participants.get(msg.id);
      state.participants.delete(msg.id);
      state.streams.delete(msg.id);
      state.streams.delete(`${msg.id}~screen`);
      if (p) toast(`${p.name} left`);
      applyEncodings();
      render();
      break;
    }
  }
}

function createPeerConnection() {
  const pc = new RTCPeerConnection({ bundlePolicy: 'max-bundle' });

  pc.onicecandidate = ({ candidate }) => {
    if (candidate) send({ type: 'candidate', candidate: candidate.toJSON() });
  };

  pc.ontrack = ({ track, streams }) => {
    const stream = streams[0];
    if (!stream) return;
    state.streams.set(stream.id, stream);
    track.onunmute = render;
    render();
  };

  pc.onconnectionstatechange = () => {
    switch (pc.connectionState) {
      case 'connected': setCallStatus(''); break;
      case 'connecting': setCallStatus('Connecting…'); break;
      case 'disconnected': setCallStatus('Connection unstable…'); break;
      case 'failed': setCallStatus('Media connection failed. Your network may be blocking it.'); break;
    }
  };
  return pc;
}

async function handleOffer(msg) {
  if (!state.pc) state.pc = createPeerConnection();
  const pc = state.pc;

  await pc.setRemoteDescription(msg.sdp);
  state.mids = msg.mids || {};

  // Point the server's receive slots at our local tracks.
  for (const [source, mid] of Object.entries(state.mids)) {
    const transceiver = pc.getTransceivers().find((t) => t.mid === mid);
    if (!transceiver) continue;
    transceiver.direction = 'sendonly';
    const track = state[source] || null;
    if (transceiver.sender.track !== track) await transceiver.sender.replaceTrack(track);
  }

  await pc.setLocalDescription(await pc.createAnswer());
  send({ type: 'answer', sdp: pc.localDescription });
  applyEncodings();
}

function senderFor(source) {
  const mid = state.mids[source];
  if (!state.pc || mid === undefined) return null;
  return state.pc.getTransceivers().find((t) => t.mid === mid)?.sender || null;
}

async function attach(source, track) {
  const sender = senderFor(source);
  if (sender && sender.track !== track) await sender.replaceTrack(track);
  applyEncodings();
}

// Bigger calls get less camera bitrate each, so everyone's download stays reasonable.
async function applyEncodings() {
  const people = state.participants.size + 1;
  const camBitrate = people <= 2 ? 1_500_000 : people <= 4 ? 800_000 : 450_000;
  const settings = {
    cam: { maxBitrate: camBitrate, maxFramerate: 30 },
    screen: { maxBitrate: 2_500_000, maxFramerate: 15 },
  };
  for (const [source, encoding] of Object.entries(settings)) {
    const sender = senderFor(source);
    if (!sender) continue;
    try {
      const params = sender.getParameters();
      if (!params.encodings?.length) continue;
      Object.assign(params.encodings[0], encoding);
      await sender.setParameters(params);
    } catch { /* parameters not ready until negotiation completes */ }
  }
}

// ---------- Rendering ----------

function render() {
  if (ui.call.hidden) return;

  const wanted = [];
  wanted.push({ key: 'self', name: `${state.name} (you)`, stream: state.localStream, mic: state.micOn, cam: !!state.cam, self: true });
  if (state.screen) wanted.push({ key: 'self~screen', name: 'Your screen', stream: new MediaStream([state.screen]), screen: true, mic: true, cam: true, self: true });

  for (const p of state.participants.values()) {
    wanted.push({ key: p.id, name: p.name, stream: state.streams.get(p.id), mic: p.mic, cam: p.cam });
    const screen = state.streams.get(`${p.id}~screen`);
    if (p.screen && screen) wanted.push({ key: `${p.id}~screen`, name: `${p.name}'s screen`, stream: screen, screen: true, mic: true, cam: true });
  }

  const keys = new Set(wanted.map((t) => t.key));
  for (const [key, el] of state.tiles) {
    if (!keys.has(key)) { el.remove(); state.tiles.delete(key); }
  }

  // Screens first so they lead the layout.
  wanted.sort((a, b) => (b.screen ? 1 : 0) - (a.screen ? 1 : 0));
  for (const t of wanted) {
    let el = state.tiles.get(t.key);
    if (!el) {
      el = ui.tileTemplate.content.firstElementChild.cloneNode(true);
      state.tiles.set(t.key, el);
    }
    const video = el.querySelector('video');
    if (t.self) video.muted = true;
    if (t.key === 'self~screen') {
      if (video.srcObject?.getVideoTracks()[0] !== state.screen) video.srcObject = t.stream;
    } else if (video.srcObject !== (t.stream || null)) {
      video.srcObject = t.stream || null;
    }
    if (video.srcObject && video.paused) video.play().catch(() => {});

    el.classList.toggle('self', !!t.self && !t.screen);
    el.classList.toggle('screen', !!t.screen);
    el.classList.toggle('mic-off', !t.mic);
    el.classList.toggle('video-off', !t.cam || !t.stream);
    el.querySelector('.name').textContent = t.name;
    el.querySelector('.avatar span').textContent = initials(t.name);
    ui.grid.appendChild(el); // keeps order; moving an element doesn't interrupt its video
  }

  layout(wanted);
  const count = state.participants.size + 1;
  ui.peopleCount.textContent = `${count} ${count === 1 ? 'person' : 'people'}`;
}

function layout(tiles) {
  const hasScreen = tiles.some((t) => t.screen);
  ui.grid.classList.toggle('has-screen', hasScreen);
  if (hasScreen) {
    ui.grid.style.setProperty('--rows', String(Math.max(1, tiles.filter((t) => !t.screen).length)));
    return;
  }
  // Choose the column count that makes 16:9 tiles as large as possible.
  const n = tiles.length;
  const { clientWidth: w, clientHeight: h } = ui.grid;
  let best = 1, bestSize = 0;
  for (let cols = 1; cols <= n; cols++) {
    const rows = Math.ceil(n / cols);
    const tileW = Math.min(w / cols, (h / rows) * (16 / 9));
    if (tileW > bestSize) { bestSize = tileW; best = cols; }
  }
  ui.grid.style.setProperty('--cols', String(best));
}

function initials(name) {
  return name.replace(/\(you\)$/, '').trim().split(/\s+/).slice(0, 2).map((w) => w[0]?.toUpperCase() || '').join('') || '?';
}

function setCallStatus(text) {
  ui.callStatus.textContent = text;
}

let toastTimer;
function toast(text) {
  ui.toast.textContent = text;
  ui.toast.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { ui.toast.hidden = true; }, Math.max(2500, text.length * 60));
}

function cleanRoom(value) {
  const room = value.trim().toLowerCase().replace(/\s+/g, '-').replace(/[^\p{L}\p{N}_-]/gu, '').slice(0, 64);
  return room || 'lobby';
}

async function copyInvite() {
  const url = `${location.origin}${location.pathname}?room=${encodeURIComponent(state.room)}`;
  try {
    await navigator.clipboard.writeText(url);
    toast('Invite link copied');
  } catch {
    toast(url);
  }
}

// ---------- Wiring ----------

ui.name.value = storage.get('name') || '';
ui.room.value = new URLSearchParams(location.search).get('room') || '';
if (ui.room.value && !ui.name.value) ui.name.focus();

if (!navigator.mediaDevices?.getDisplayMedia) ui.screenBtn.hidden = true;

ui.form.addEventListener('submit', join);
ui.lobbyMic.onclick = ui.micBtn.onclick = () => setMic(!state.micOn);
ui.lobbyCam.onclick = ui.camBtn.onclick = () => setCam(!state.camOn);
ui.screenBtn.onclick = toggleScreen;
ui.inviteBtn.onclick = copyInvite;
ui.leaveBtn.onclick = leave;

document.addEventListener('keydown', (e) => {
  if (ui.call.hidden || e.target.closest('input') || e.metaKey || e.ctrlKey || e.altKey) return;
  if (e.key === 'm') setMic(!state.micOn);
  if (e.key === 'v') setCam(!state.camOn);
});

new ResizeObserver(() => render()).observe(ui.grid);
window.addEventListener('pagehide', () => state.ws?.close(1000));

startLocalMedia();
