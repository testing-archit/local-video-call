package sfu

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func newTestSFU(t *testing.T, maxPeers, maxRooms int) *SFU {
	t.Helper()
	s, err := New(Config{RTCPort: 0, MaxPeers: maxPeers, MaxRooms: maxRooms, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestRoomCapacity(t *testing.T) {
	s := newTestSFU(t, 2, 10)

	a, err := s.Join("r", "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Join("r", "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Join("r", "c"); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("third join: got %v, want ErrRoomFull", err)
	}

	a.Close()
	c, err := s.Join("r", "c")
	if err != nil {
		t.Fatalf("join after a seat freed: %v", err)
	}
	if got := s.Stats(); got.Rooms != 1 || got.Peers != 2 {
		t.Fatalf("stats = %+v, want 1 room, 2 peers", got)
	}

	b.Close()
	c.Close()
	if got := s.Stats(); got.Rooms != 0 || got.Peers != 0 {
		t.Fatalf("stats after everyone left = %+v, want empty", got)
	}
}

func TestRoomLimit(t *testing.T) {
	s := newTestSFU(t, 10, 1)
	p, err := s.Join("one", "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Join("two", "b"); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("got %v, want ErrTooManyRooms", err)
	}
	p.Close()
	if _, err := s.Join("two", "b"); err != nil {
		t.Fatalf("join after room freed: %v", err)
	}
}

func TestWelcomeAndOffer(t *testing.T) {
	s := newTestSFU(t, 10, 10)
	a, _ := s.Join("r", "Alice")
	defer a.Close()

	if m := <-a.Outbox(); !contains(m, `"type":"welcome"`) || !contains(m, `"name":"Alice"`) {
		t.Fatalf("first message = %s, want welcome", m)
	}
	if m := <-a.Outbox(); !contains(m, `"type":"offer"`) || !contains(m, `"mids"`) {
		t.Fatalf("second message = %s, want offer with mids", m)
	}

	b, _ := s.Join("r", "Bob")
	defer b.Close()
	if m := <-a.Outbox(); !contains(m, `"type":"participant-joined"`) || !contains(m, `"name":"Bob"`) {
		t.Fatalf("Alice got %s, want participant-joined for Bob", m)
	}
}

func contains(b []byte, s string) bool { return strings.Contains(string(b), s) }
