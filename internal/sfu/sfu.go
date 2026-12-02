// Package sfu is a small selective forwarding unit built on Pion.
//
// Every participant keeps one PeerConnection to the server. The server receives each
// participant's microphone, camera and screen once and forwards those packets, unchanged,
// to everyone else in the room. Nothing is decoded or re-encoded.
package sfu

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

var (
	ErrRoomFull     = errors.New("room is full")
	ErrTooManyRooms = errors.New("server is busy: too many active rooms")
)

// Config controls the media server.
type Config struct {
	// RTCPort is the single UDP and TCP port all WebRTC media uses.
	RTCPort int
	// PublicIP, when set, is advertised to browsers instead of the machine's own addresses.
	// Needed on cloud VMs and inside containers, where the local address isn't reachable.
	PublicIP string
	// MaxPeers is the most people allowed in one room.
	MaxPeers int
	// MaxRooms is the most rooms allowed at once.
	MaxRooms int
	Logger   *slog.Logger
}

// SFU owns the WebRTC API and all rooms.
type SFU struct {
	cfg   Config
	api   *webrtc.API
	log   *slog.Logger
	udp   io.Closer
	tcp   io.Closer
	mu    sync.Mutex
	rooms map[string]*Room
}

// New binds the media port and prepares the WebRTC API.
func New(cfg Config) (*SFU, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	// VP8 and Opus only: every browser can both send and receive them, so a forwarded
	// track always plays for every subscriber without transcoding.
	media := &webrtc.MediaEngine{}
	feedback := []webrtc.RTCPFeedback{
		{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"},
		{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "transport-cc"},
	}
	if err := media.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000, RTCPFeedback: feedback},
		PayloadType:        96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if err := media.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"},
		PayloadType:        111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}

	interceptors := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(media, interceptors); err != nil {
		return nil, err
	}

	// All peers share one UDP port (and one TCP port for networks that block UDP),
	// so the firewall needs exactly one rule. The UDP mux binds the port on each
	// IPv4 interface rather than on 0.0.0.0, so replies leave from the address the
	// browser sent to.
	udp, err := ice.NewMultiUDPMuxFromPort(cfg.RTCPort,
		ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4),
		ice.UDPMuxFromPortWithInterfaceFilter(usableInterface),
	)
	if err != nil {
		return nil, fmt.Errorf("listen udp %d: %w", cfg.RTCPort, err)
	}
	tcpListener, err := net.ListenTCP("tcp4", &net.TCPAddr{Port: cfg.RTCPort})
	if err != nil {
		udp.Close()
		return nil, fmt.Errorf("listen tcp %d: %w", cfg.RTCPort, err)
	}
	tcp := ice.NewTCPMuxDefault(ice.TCPMuxParams{
		Listener:        tcpListener,
		ReadBufferSize:  64,
		WriteBufferSize: 4 << 20, // don't let one slow TCP client block everyone's media
	})

	settings := webrtc.SettingEngine{}
	settings.SetICEUDPMux(udp)
	settings.SetICETCPMux(tcp)
	settings.SetInterfaceFilter(usableInterface)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
	if cfg.PublicIP != "" {
		if err := settings.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
			External:        []string{cfg.PublicIP},
			AsCandidateType: webrtc.ICECandidateTypeHost,
		}); err != nil {
			udp.Close()
			tcp.Close()
			return nil, err
		}
	}

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(media),
		webrtc.WithInterceptorRegistry(interceptors),
		webrtc.WithSettingEngine(settings),
	)

	return &SFU{cfg: cfg, api: api, log: cfg.Logger, udp: udp, tcp: tcp, rooms: map[string]*Room{}}, nil
}

// Close releases the media port. Peers should already be gone.
func (s *SFU) Close() {
	s.udp.Close()
	s.tcp.Close()
}

// Stats is a snapshot for the health endpoint.
type Stats struct {
	Rooms int `json:"rooms"`
	Peers int `json:"peers"`
}

func (s *SFU) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{Rooms: len(s.rooms)}
	for _, r := range s.rooms {
		st.Peers += r.size()
	}
	return st
}

// Join creates a peer in the named room. The caller must drain peer.Outbox() to the
// client, feed client messages to peer.Handle, and call peer.Close when the client goes.
func (s *SFU) Join(roomName, name string) (*Peer, error) {
	s.mu.Lock()
	room, ok := s.rooms[roomName]
	if !ok {
		if len(s.rooms) >= s.cfg.MaxRooms {
			s.mu.Unlock()
			return nil, ErrTooManyRooms
		}
		room = newRoom(s, roomName)
		s.rooms[roomName] = room
	}
	// Reserve the seat while holding s.mu so an emptying room can't be deleted under us.
	if !room.reserve() {
		s.mu.Unlock()
		return nil, ErrRoomFull
	}
	s.mu.Unlock()

	peer, err := newPeer(s, room, randomID(), name)
	if err != nil {
		room.release()
		s.dropIfEmpty(room)
		return nil, err
	}
	room.join(peer)
	return peer, nil
}

func (s *SFU) dropIfEmpty(r *Room) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.empty() && s.rooms[r.name] == r {
		delete(s.rooms, r.name)
	}
}

// usableInterface skips container bridges, whose addresses browsers can never reach.
func usableInterface(name string) bool {
	for _, prefix := range []string{"docker", "br-", "veth", "virbr"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
