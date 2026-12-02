package sfu

import "github.com/pion/webrtc/v4"

// Source is what a published track carries.
type Source string

const (
	SourceMic    Source = "mic"
	SourceCam    Source = "cam"
	SourceScreen Source = "screen"
)

// Participant is the public view of a peer, sent to everyone in the room.
type Participant struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mic    bool   `json:"mic"`
	Cam    bool   `json:"cam"`
	Screen bool   `json:"screen"`
}

// Message is the single JSON envelope used on the signaling WebSocket in both directions.
//
// Client to server: answer, candidate, state, screen-start, screen-stop.
// Server to client: welcome, offer, participant-joined, participant-updated, participant-left, error.
//
// The server is always the offerer. Each offer lists, in mids, the transceivers the
// client should send its microphone, camera and screen on.
type Message struct {
	Type         string                     `json:"type"`
	SDP          *webrtc.SessionDescription `json:"sdp,omitempty"`
	Candidate    *webrtc.ICECandidateInit   `json:"candidate,omitempty"`
	Mids         map[Source]string          `json:"mids,omitempty"`
	Self         *Participant               `json:"self,omitempty"`
	Participant  *Participant               `json:"participant,omitempty"`
	Participants []Participant              `json:"participants,omitempty"`
	ID           string                     `json:"id,omitempty"`
	Mic          *bool                      `json:"mic,omitempty"`
	Cam          *bool                      `json:"cam,omitempty"`
	Error        string                     `json:"error,omitempty"`
}
