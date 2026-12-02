package sfu

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

const outboxSize = 128

// Peer is one participant's connection to the server.
type Peer struct {
	id   string
	sfu  *SFU
	room *Room
	pc   *webrtc.PeerConnection
	log  *slog.Logger

	outbox    chan []byte
	done      chan struct{}
	closeOnce sync.Once

	mu         sync.Mutex // guards the fields below
	info       Participant
	recv       map[Source]*webrtc.RTPTransceiver // transceivers the client publishes on
	published  map[Source]*forwardTrack          // tracks this peer is publishing
	senders    map[string]*webrtc.RTPSender      // forwarded track id -> sender to this peer
	pendingICE []webrtc.ICECandidateInit

	negMu      sync.Mutex // serializes offer/answer
	pendingNeg bool
}

func newPeer(s *SFU, room *Room, id, name string) (*Peer, error) {
	pc, err := s.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}

	p := &Peer{
		id: id, sfu: s, room: room, pc: pc,
		log:       s.log.With("room", room.name, "peer", id),
		outbox:    make(chan []byte, outboxSize),
		done:      make(chan struct{}),
		info:      Participant{ID: id, Name: name},
		recv:      map[Source]*webrtc.RTPTransceiver{},
		published: map[Source]*forwardTrack{},
		senders:   map[string]*webrtc.RTPSender{},
	}

	for _, src := range []Source{SourceMic, SourceCam} {
		if err := p.addRecvTransceiver(src); err != nil {
			pc.Close()
			return nil, err
		}
	}

	pc.OnTrack(p.onTrack)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		p.log.Debug("connection state", "state", state.String())
		if state == webrtc.PeerConnectionStateFailed {
			p.Close()
		}
	})
	return p, nil
}

func (p *Peer) addRecvTransceiver(src Source) error {
	kind := webrtc.RTPCodecTypeVideo
	if src == SourceMic {
		kind = webrtc.RTPCodecTypeAudio
	}
	t, err := p.pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.recv[src] = t
	p.mu.Unlock()
	return nil
}

// Outbox yields JSON messages to write to the client. Stop reading once Done is closed.
func (p *Peer) Outbox() <-chan []byte { return p.outbox }

// Done is closed when the peer closes.
func (p *Peer) Done() <-chan struct{} { return p.done }

func (p *Peer) ID() string { return p.id }

// Close leaves the room and tears down the connection. Safe to call more than once.
func (p *Peer) Close() {
	p.closeOnce.Do(func() {
		close(p.done)
		p.room.leave(p)
		_ = p.pc.Close()
	})
}

func (p *Peer) participant() Participant {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.info
}

// send queues a message for the client. A client that can't keep up is disconnected
// rather than allowed to block the room.
func (p *Peer) send(m Message) {
	b, err := json.Marshal(m)
	if err != nil {
		p.log.Error("marshal", "err", err)
		return
	}
	select {
	case <-p.done:
	case p.outbox <- b:
	default:
		p.log.Warn("outbox full, disconnecting")
		go p.Close()
	}
}

// Handle processes one message from the client.
func (p *Peer) Handle(raw []byte) error {
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("bad message: %w", err)
	}

	switch m.Type {
	case "answer":
		if m.SDP == nil || m.SDP.Type != webrtc.SDPTypeAnswer {
			return errors.New("answer without sdp")
		}
		return p.handleAnswer(*m.SDP)

	case "candidate":
		if m.Candidate == nil {
			return nil
		}
		p.mu.Lock()
		if p.pc.RemoteDescription() == nil {
			p.pendingICE = append(p.pendingICE, *m.Candidate)
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()
		return p.pc.AddICECandidate(*m.Candidate)

	case "state":
		p.mu.Lock()
		if m.Mic != nil {
			p.info.Mic = *m.Mic
		}
		if m.Cam != nil {
			p.info.Cam = *m.Cam
		}
		p.mu.Unlock()
		p.room.updated(p)

	case "screen-start":
		p.mu.Lock()
		p.info.Screen = true
		_, haveTransceiver := p.recv[SourceScreen]
		p.mu.Unlock()
		if !haveTransceiver {
			if err := p.addRecvTransceiver(SourceScreen); err != nil {
				return err
			}
			p.negotiate()
		}
		p.room.updated(p)

	case "screen-stop":
		// The screen track stays negotiated so a later share reuses it without renegotiating.
		// Subscribers hide it based on the participant's screen flag.
		p.mu.Lock()
		p.info.Screen = false
		p.mu.Unlock()
		p.room.updated(p)

	default:
		return fmt.Errorf("unknown message type %q", m.Type)
	}
	return nil
}

// negotiate sends a fresh offer, or marks one as due if an offer is already outstanding.
func (p *Peer) negotiate() {
	p.negMu.Lock()
	defer p.negMu.Unlock()
	p.negotiateLocked()
}

func (p *Peer) negotiateLocked() {
	if p.pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		return
	}
	if p.pc.SignalingState() != webrtc.SignalingStateStable {
		p.pendingNeg = true
		return
	}
	p.pendingNeg = false

	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		p.log.Error("create offer", "err", err)
		return
	}
	gathered := webrtc.GatheringCompletePromise(p.pc)
	if err := p.pc.SetLocalDescription(offer); err != nil {
		p.log.Error("set local description", "err", err)
		return
	}
	// The server's candidates are all known up front (one shared port), so send them in
	// the offer instead of trickling them.
	select {
	case <-gathered:
	case <-time.After(2 * time.Second):
	}

	p.mu.Lock()
	mids := map[Source]string{}
	for src, t := range p.recv {
		if mid := t.Mid(); mid != "" {
			mids[src] = mid
		}
	}
	p.mu.Unlock()

	p.send(Message{Type: "offer", SDP: p.pc.LocalDescription(), Mids: mids})
}

func (p *Peer) handleAnswer(answer webrtc.SessionDescription) error {
	p.negMu.Lock()
	defer p.negMu.Unlock()

	if err := p.pc.SetRemoteDescription(answer); err != nil {
		return fmt.Errorf("set remote description: %w", err)
	}

	p.mu.Lock()
	pending := p.pendingICE
	p.pendingICE = nil
	p.mu.Unlock()
	for _, c := range pending {
		_ = p.pc.AddICECandidate(c)
	}

	if p.pendingNeg {
		p.negotiateLocked()
	}
	return nil
}

// onTrack runs when the client starts sending a track: publish it and pump its packets.
func (p *Peer) onTrack(remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
	p.mu.Lock()
	var src Source
	for s, t := range p.recv {
		if t.Receiver() == receiver {
			src = s
		}
	}
	p.mu.Unlock()
	if src == "" {
		p.log.Warn("track on unknown transceiver", "kind", remote.Kind().String())
		return
	}

	streamID := p.id
	if src == SourceScreen {
		streamID = p.id + "~screen"
	}
	id := p.id + "-" + string(src)
	local, err := webrtc.NewTrackLocalStaticRTP(remote.Codec().RTPCodecCapability, id, streamID)
	if err != nil {
		p.log.Error("new local track", "err", err)
		return
	}

	ft := &forwardTrack{id: id, owner: p, source: src, ssrc: remote.SSRC(), local: local}
	p.mu.Lock()
	p.published[src] = ft
	p.mu.Unlock()
	p.log.Info("publishing", "source", src, "codec", remote.Codec().MimeType)
	p.room.publish(ft)

	buf := make([]byte, 1500)
	for {
		n, _, err := remote.Read(buf)
		if err != nil {
			return
		}
		// A write error only means a subscriber went away; keep forwarding to the rest.
		_, _ = local.Write(buf[:n])
	}
}

// syncSubscriptions adds and removes forwarded tracks so this peer receives every track
// in the room except its own. It reports whether an offer is needed. Called with room.mu held.
func (p *Peer) syncSubscriptions(tracks map[string]*forwardTrack) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	changed := false
	for id, sender := range p.senders {
		if _, ok := tracks[id]; !ok {
			_ = p.pc.RemoveTrack(sender)
			delete(p.senders, id)
			changed = true
		}
	}
	for id, t := range tracks {
		if t.owner == p {
			continue
		}
		if _, ok := p.senders[id]; ok {
			continue
		}
		// Always a new sendonly transceiver: AddTrack could reuse one of this peer's
		// receive transceivers and break its publishing.
		tr, err := p.pc.AddTransceiverFromTrack(t.local, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		if err != nil {
			p.log.Error("add forwarded track", "track", id, "err", err)
			continue
		}
		p.senders[id] = tr.Sender()
		go readSenderRTCP(tr.Sender(), t)
		t.requestKeyframe()
		changed = true
	}
	return changed
}

// readSenderRTCP relays keyframe requests from a subscriber back to the publisher.
// Reading also lets the interceptors (NACK, reports) process the subscriber's RTCP.
func readSenderRTCP(sender *webrtc.RTPSender, t *forwardTrack) {
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, pkt := range packets {
			switch pkt.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				t.requestKeyframe()
			}
		}
	}
}
