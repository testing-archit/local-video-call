// Package server exposes the web page, the signaling WebSocket and a health endpoint.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/coder/websocket"

	"github.com/testing-archit/local-video-call/internal/sfu"
)

const (
	maxMessageBytes = 64 << 10
	writeTimeout    = 10 * time.Second
	pingInterval    = 20 * time.Second
)

// Close codes the page understands.
const (
	closeRoomFull = 4000
	closeBusy     = 4001
)

type Server struct {
	sfu    *sfu.SFU
	static fs.FS
	log    *slog.Logger
}

func New(s *sfu.SFU, static fs.FS, log *slog.Logger) *Server {
	return &Server{sfu: s, static: static, log: log}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", s.handleWS)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.Handle("GET /", staticHandler(s.static))
	return securityHeaders(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.sfu.Stats())
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	room := CleanRoom(r.URL.Query().Get("room"))
	name := CleanName(r.URL.Query().Get("name"))

	// Accept checks that the Origin matches the Host, so other sites can't open calls.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(maxMessageBytes)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	peer, err := s.sfu.Join(room, name)
	if err != nil {
		code := websocket.StatusInternalError
		switch {
		case errors.Is(err, sfu.ErrRoomFull):
			code = closeRoomFull
		case errors.Is(err, sfu.ErrTooManyRooms):
			code = closeBusy
		default:
			s.log.Error("join", "err", err)
		}
		conn.Close(code, err.Error())
		return
	}
	defer peer.Close()

	go s.writeLoop(ctx, cancel, conn, peer)

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if err := peer.Handle(data); err != nil {
			s.log.Warn("client message", "peer", peer.ID(), "err", err)
		}
	}
}

func (s *Server) writeLoop(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, peer *sfu.Peer) {
	defer cancel()
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-peer.Done():
			conn.Close(websocket.StatusNormalClosure, "")
			return
		case msg := <-peer.Outbox():
			wctx, done := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(wctx, websocket.MessageText, msg)
			done()
			if err != nil {
				return
			}
		case <-ping.C:
			pctx, done := context.WithTimeout(ctx, writeTimeout)
			err := conn.Ping(pctx)
			done()
			if err != nil {
				return
			}
		}
	}
}

// CleanRoom limits room names to 64 letters, digits, '-' and '_', lowercased.
func CleanRoom(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if b.Len() >= 64 {
			break
		}
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "lobby"
	}
	return b.String()
}

// CleanName trims a display name to 32 printable characters.
func CleanName(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if n >= 32 {
			break
		}
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			n++
		}
	}
	if out := strings.TrimSpace(b.String()); out != "" {
		return out
	}
	return "Guest"
}

func staticHandler(static fs.FS) http.Handler {
	files := http.FileServerFS(static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; media-src 'self' blob:; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(self), microphone=(self), display-capture=(self)")
		next.ServeHTTP(w, r)
	})
}
