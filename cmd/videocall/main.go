// Command videocall runs the group video call server: web page, signaling and media forwarding
// in one process.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/testing-archit/local-video-call/internal/server"
	"github.com/testing-archit/local-video-call/internal/sfu"
	"github.com/testing-archit/local-video-call/web"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check that a server on ADDR is healthy, then exit (for container health checks)")
	flag.Parse()

	addr := env("ADDR", ":8080")
	if *healthcheck {
		os.Exit(checkHealth(addr))
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel()}))

	media, err := sfu.New(sfu.Config{
		RTCPort:  envInt("RTC_PORT", 50000),
		PublicIP: os.Getenv("PUBLIC_IP"),
		MaxPeers: envInt("MAX_PEERS", 10),
		MaxRooms: envInt("MAX_ROOMS", 50),
		Logger:   log,
	})
	if err != nil {
		log.Error("start media server", "err", err)
		os.Exit(1)
	}
	defer media.Close()

	srv := &http.Server{
		Addr:              addr,
		Handler:           server.New(media, web.Static(), log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("listening", "addr", addr, "rtc_port", envInt("RTC_PORT", 50000), "public_ip", os.Getenv("PUBLIC_IP"))
		var err error
		if cert, key := os.Getenv("TLS_CERT"), os.Getenv("TLS_KEY"); cert != "" && key != "" {
			// Direct HTTPS, for using it on a local network without a reverse proxy:
			// browsers only allow the camera on secure pages.
			err = srv.ListenAndServeTLS(cert, key)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func checkHealth(addr string) int {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil && v > 0 {
		return v
	}
	return fallback
}

func logLevel() slog.Level {
	if os.Getenv("LOG_LEVEL") == "debug" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}
