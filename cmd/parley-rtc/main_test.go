package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/rtc"
	"golang.org/x/net/websocket"
)

func configureRTC(t *testing.T) {
	t.Helper()
	for _, key := range []string{"PUBLIC_URL", "UDP_PORT", "UDP_MIN", "UDP_MAX", "ADVERTISE_IP", "BROWSER_ORIGINS", "ADMISSION_URL", "ADMISSION_KEY", "SPEECH_URL", "SPEECH_KEY", "TRUSTED_PROXIES", "DRAIN_WAIT"} {
		t.Setenv("PARLEY_RTC_"+key, "")
	}
	t.Setenv("PARLEY_RTC_KEY", strings.Repeat("k", 32))
	t.Setenv("PARLEY_RTC_LISTEN", "127.0.0.1:0")
	t.Setenv("PARLEY_RTC_ADMIN_LISTEN", "127.0.0.1:0")
	t.Setenv("NOTIFY_SOCKET", "")
}

func TestRTCReadyAndShutdown(t *testing.T) {
	configureRTC(t)
	// Keep the unixgram socket path below the macOS length limit.
	dir, err := os.MkdirTemp("/tmp", "rtc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "n")
	socket, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	t.Setenv("NOTIFY_SOCKET", path)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PARLEY_RTC_LISTEN", addr)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	deadline, _ := ctx.Deadline()
	if err := socket.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var message [32]byte
	n, _, err := socket.ReadFromUnix(message[:])
	if err != nil || string(message[:n]) != "READY=1" {
		t.Fatalf("expected readiness after both listeners started: %v", err)
	}
	// Neither upgraded client sends a first frame or acknowledges a close.
	// Waiting for either handshake timeout would exceed the shutdown budget.
	var clients []*websocket.Conn
	for _, path := range []string{rtc.SignalPath, rtc.ManagedSignalPath} {
		client, err := websocket.Dial("ws://"+addr+path, "", "http://127.0.0.1:7880")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		clients = append(clients, client)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited for a silent client")
	}
	for i, client := range clients {
		_ = client.SetReadDeadline(time.Now().Add(time.Second))
		var frame string
		if err := websocket.Message.Receive(client, &frame); !errors.Is(err, io.EOF) {
			t.Fatalf("v%d socket still open after shutdown: %v", i+1, err)
		}
	}
}

func TestRTCDrainsBeforeItStops(t *testing.T) {
	configureRTC(t)
	t.Setenv("PARLEY_RTC_DRAIN_WAIT", "1m")
	var addrs [2]string
	for i, name := range []string{"PARLEY_RTC_LISTEN", "PARLEY_RTC_ADMIN_LISTEN"} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		addrs[i] = l.Addr().String()
		t.Setenv(name, addrs[i])
		l.Close()
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	node, err := native.New("http://"+addrs[1], strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	status := func(what string, ok func(media.NodeStatus) bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if s, err := node.Status(t.Context(), "default"); err == nil && ok(s) {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("%s: %+v %v", what, s, err)
			}
		}
	}
	status("not started", func(media.NodeStatus) bool { return true })
	join := media.Join{SessionID: uuid.NewString(), Capacity: 2, Identity: "a", Role: "member", Policy: media.PolicyAudio, Generation: 1}
	ticket, err := node.Issue(t.Context(), join)
	if err != nil {
		t.Fatal(err)
	}
	client, err := websocket.Dial("ws://"+addrs[0]+rtc.ManagedSignalPath, "", "http://127.0.0.1:7880")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := websocket.JSON.Send(client, map[string]string{"type": "join", "token": ticket.Token}); err != nil {
		t.Fatal(err)
	}
	status("not joined", func(s media.NodeStatus) bool { return s.Peers == 1 })
	stop()
	status("not draining", func(s media.NodeStatus) bool { return s.Draining && s.Rooms == 1 })
	select {
	case err := <-done:
		t.Fatalf("stopped with a room in use: %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	client.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running after the last room emptied")
	}
}

func TestRTCAdminBindFailureReleasesPublicListener(t *testing.T) {
	configureRTC(t)
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reserved.Addr().String()
	t.Setenv("PARLEY_RTC_LISTEN", addr)
	t.Setenv("PARLEY_RTC_ADMIN_LISTEN", addr)
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := run(ctx); err == nil || !strings.Contains(err.Error(), "admin") {
		t.Fatalf("expected admin bind failure: %v", err)
	}
	rebound, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("public port still held after failed startup: %v", err)
	}
	rebound.Close()
}
