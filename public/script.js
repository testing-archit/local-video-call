const localVideo = document.getElementById('localVideo');
const remoteVideo = document.getElementById('remoteVideo');
const statusEl = document.getElementById('status');
const roomInput = document.getElementById('room');
const joinButton = document.getElementById('join');
const micButton = document.getElementById('toggleMic');
const camButton = document.getElementById('toggleCam');
const leaveButton = document.getElementById('leave');

const ICE_SERVERS = [{ urls: 'stun:stun.l.google.com:19302' }];

let localStream = null;
let socket = null;
let pc = null;
let pendingCandidates = [];
// Handle signaling messages one at a time so async steps never interleave.
let queue = Promise.resolve();

roomInput.value = new URLSearchParams(location.search).get('room') || 'lobby';

function setStatus(text) {
  statusEl.textContent = text;
}

function setInCall(inCall) {
  joinButton.hidden = inCall;
  roomInput.disabled = inCall;
  micButton.hidden = camButton.hidden = leaveButton.hidden = !inCall;
}

function send(message) {
  if (socket && socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message));
}

async function join() {
  const room = roomInput.value.trim() || 'lobby';
  history.replaceState(null, '', `?room=${encodeURIComponent(room)}`);
  joinButton.disabled = true;

  if (!localStream) {
    if (!navigator.mediaDevices?.getUserMedia) {
      setStatus('Camera access needs a secure page: open this over https:// or on localhost.');
      joinButton.disabled = false;
      return;
    }
    try {
      setStatus('Waiting for camera and microphone…');
      localStream = await navigator.mediaDevices.getUserMedia({ video: true, audio: true });
      localVideo.srcObject = localStream;
    } catch (err) {
      setStatus(`Could not use camera/microphone: ${err.message}`);
      joinButton.disabled = false;
      return;
    }
  }

  const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
  socket = new WebSocket(`${scheme}://${location.host}/ws?room=${encodeURIComponent(room)}`);
  socket.onopen = () => setInCall(true);
  socket.onmessage = (event) => {
    const message = JSON.parse(event.data);
    queue = queue.then(() => handle(message)).catch((err) => {
      console.error('Signaling error', err);
      setStatus(`Error: ${err.message}`);
    });
  };
  socket.onclose = (event) => {
    closePeer();
    socket = null;
    setInCall(false);
    joinButton.disabled = false;
    if (event.code === 4000) setStatus(`Room "${room}" already has two people in it.`);
    else if (event.code !== 1000) setStatus('Disconnected from the server.');
  };
  joinButton.disabled = false;
}

async function handle(message) {
  switch (message.type) {
    case 'joined':
      setStatus(message.peers === 1 ? 'Waiting for someone to join this room…' : 'Connecting…');
      break;

    case 'peer-joined': {
      setStatus('Someone joined. Connecting…');
      createPeer();
      await pc.setLocalDescription(await pc.createOffer());
      send({ type: 'offer', sdp: pc.localDescription });
      break;
    }

    case 'offer':
      createPeer();
      await pc.setRemoteDescription(message.sdp);
      await flushCandidates();
      await pc.setLocalDescription(await pc.createAnswer());
      send({ type: 'answer', sdp: pc.localDescription });
      break;

    case 'answer':
      if (!pc) return;
      await pc.setRemoteDescription(message.sdp);
      await flushCandidates();
      break;

    case 'candidate':
      if (pc && pc.remoteDescription) await pc.addIceCandidate(message.candidate);
      else pendingCandidates.push(message.candidate);
      break;

    case 'peer-left':
      closePeer();
      setStatus('The other person left. Waiting for someone to join…');
      break;
  }
}

function createPeer() {
  closePeer();
  pc = new RTCPeerConnection({ iceServers: ICE_SERVERS });
  localStream.getTracks().forEach((track) => pc.addTrack(track, localStream));

  pc.onicecandidate = (event) => {
    if (event.candidate) send({ type: 'candidate', candidate: event.candidate });
  };
  pc.ontrack = (event) => {
    remoteVideo.srcObject = event.streams[0];
  };
  pc.onconnectionstatechange = () => {
    const state = pc?.connectionState;
    if (state === 'connected') setStatus('Connected');
    else if (state === 'failed') setStatus('Connection failed. The two devices could not reach each other.');
    else if (state === 'disconnected') setStatus('Connection interrupted…');
  };
}

async function flushCandidates() {
  const candidates = pendingCandidates;
  pendingCandidates = [];
  for (const candidate of candidates) await pc.addIceCandidate(candidate);
}

function closePeer() {
  if (pc) {
    pc.ontrack = pc.onicecandidate = pc.onconnectionstatechange = null;
    pc.close();
    pc = null;
  }
  pendingCandidates = [];
  remoteVideo.srcObject = null;
}

function leave() {
  if (socket) socket.close(1000);
  closePeer();
  localStream?.getTracks().forEach((track) => track.stop());
  localStream = null;
  localVideo.srcObject = null;
  setStatus('You left the call.');
}

function toggleTrack(kind, button, onLabel, offLabel) {
  const track = localStream?.getTracks().find((t) => t.kind === kind);
  if (!track) return;
  track.enabled = !track.enabled;
  button.textContent = track.enabled ? onLabel : offLabel;
  button.setAttribute('aria-pressed', String(!track.enabled));
}

joinButton.onclick = join;
roomInput.onkeydown = (e) => { if (e.key === 'Enter') join(); };
leaveButton.onclick = leave;
micButton.onclick = () => toggleTrack('audio', micButton, 'Mute', 'Unmute');
camButton.onclick = () => toggleTrack('video', camButton, 'Camera off', 'Camera on');
window.addEventListener('pagehide', () => socket?.close(1000));
