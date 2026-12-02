package sfu

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// forwardTrack is one published track and the local track that fans it out to subscribers.
type forwardTrack struct {
	id      string
	owner   *Peer
	source  Source
	ssrc    webrtc.SSRC
	local   *webrtc.TrackLocalStaticRTP
	lastPLI atomic.Int64
}

// requestKeyframe asks the publisher for a new keyframe, at most twice a second.
// Subscribers need one when they first subscribe and after packet loss.
func (t *forwardTrack) requestKeyframe() {
	if t.source == SourceMic {
		return
	}
	now := time.Now().UnixMilli()
	last := t.lastPLI.Load()
	if now-last < 500 || !t.lastPLI.CompareAndSwap(last, now) {
		return
	}
	_ = t.owner.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(t.ssrc)}})
}

// Room holds the peers and published tracks of one call.
type Room struct {
	sfu      *SFU
	name     string
	reserved int // seats taken, including peers still being set up

	mu     sync.Mutex
	peers  map[string]*Peer
	tracks map[string]*forwardTrack
}

func newRoom(s *SFU, name string) *Room {
	return &Room{sfu: s, name: name, peers: map[string]*Peer{}, tracks: map[string]*forwardTrack{}}
}

// reserve and release are called with sfu.mu held.
func (r *Room) reserve() bool {
	if r.reserved >= r.sfu.cfg.MaxPeers {
		return false
	}
	r.reserved++
	return true
}

func (r *Room) release() { r.reserved-- }

func (r *Room) empty() bool { return r.reserved == 0 }

func (r *Room) size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.peers)
}

// join adds a ready peer, tells everyone, subscribes it to existing tracks and sends its first offer.
func (r *Room) join(p *Peer) {
	r.mu.Lock()
	others := make([]Participant, 0, len(r.peers))
	for _, o := range r.peers {
		others = append(others, o.participant())
	}
	r.peers[p.id] = p
	self := p.participant()
	p.send(Message{Type: "welcome", Self: &self, Participants: others})
	r.broadcastLocked(p, Message{Type: "participant-joined", Participant: &self})
	p.syncSubscriptions(r.tracks)
	r.mu.Unlock()

	r.sfu.log.Info("peer joined", "room", r.name, "peer", p.id, "name", self.Name, "peers", len(others)+1)
	p.negotiate()
}

// leave removes a peer and everything it published.
func (r *Room) leave(p *Peer) {
	r.mu.Lock()
	if _, ok := r.peers[p.id]; !ok {
		r.mu.Unlock()
		return
	}
	delete(r.peers, p.id)
	for id, t := range r.tracks {
		if t.owner == p {
			delete(r.tracks, id)
		}
	}
	r.broadcastLocked(p, Message{Type: "participant-left", ID: p.id})
	changed := r.syncLocked()
	remaining := len(r.peers)
	r.mu.Unlock()

	for _, o := range changed {
		o.negotiate()
	}

	r.sfu.mu.Lock()
	r.release()
	r.sfu.mu.Unlock()
	r.sfu.dropIfEmpty(r)
	r.sfu.log.Info("peer left", "room", r.name, "peer", p.id, "peers", remaining)
}

// publish starts forwarding a new track to everyone else.
func (r *Room) publish(t *forwardTrack) {
	r.mu.Lock()
	if _, ok := r.peers[t.owner.id]; !ok {
		r.mu.Unlock()
		return
	}
	r.tracks[t.id] = t
	changed := r.syncLocked()
	r.mu.Unlock()

	for _, o := range changed {
		o.negotiate()
	}
}

// updated tells the others that a peer's mic, camera or screen state changed.
func (r *Room) updated(p *Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	info := p.participant()
	r.broadcastLocked(p, Message{Type: "participant-updated", Participant: &info})
}

// syncLocked brings every peer's subscriptions in line with r.tracks and returns those that need a new offer.
func (r *Room) syncLocked() []*Peer {
	var changed []*Peer
	for _, p := range r.peers {
		if p.syncSubscriptions(r.tracks) {
			changed = append(changed, p)
		}
	}
	return changed
}

func (r *Room) broadcastLocked(from *Peer, m Message) {
	for _, p := range r.peers {
		if p != from {
			p.send(m)
		}
	}
}
