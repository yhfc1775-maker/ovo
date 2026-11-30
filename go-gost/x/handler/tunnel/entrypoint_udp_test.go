package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/go-gost/core/handler"
	"github.com/go-gost/core/ingress"
	"github.com/go-gost/core/logger"
	"github.com/go-gost/gosocks5"
	"github.com/go-gost/relay"
	xingress "github.com/go-gost/x/ingress"
	"github.com/go-gost/x/internal/util/mux"
	xlogger "github.com/go-gost/x/logger"
	mdx "github.com/go-gost/x/metadata"
	"github.com/google/uuid"
	"strconv"
)

func testLogger() logger.Logger {
	return xlogger.NewLogger(xlogger.OutputOption(io.Discard))
}

// TestFrameConnRoundTrip verifies the tunnel UDP stream framing:
// each datagram is a 2-byte big-endian length prefix followed by
// the datagram bytes.
func TestFrameConnRoundTrip(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	fa := &frameConn{Conn: a}
	fb := &frameConn{Conn: b}

	go func() {
		_, _ = fb.Write([]byte("hello-frame"))
	}()
	buf := make([]byte, 64)
	n, err := fa.Read(buf)
	if err != nil || string(buf[:n]) != "hello-frame" {
		t.Fatalf("read got %q err=%v", buf[:n], err)
	}

	// A short read keeps the remainder for the next Read.
	go func() {
		_, _ = fa.Write([]byte("0123456789"))
	}()
	small := make([]byte, 4)
	n, err = fb.Read(small)
	if err != nil || string(small[:n]) != "0123" {
		t.Fatalf("short read got %q err=%v", small[:n], err)
	}
	rest := make([]byte, 6)
	n, err = fb.Read(rest)
	if err != nil || string(rest[:n]) != "456789" {
		t.Fatalf("remainder read got %q err=%v", rest[:n], err)
	}
}

// TestReplayPacketConn verifies the first datagram is replayed
// once, then reads delegate to the wrapped PacketConn.
func TestReplayPacketConn(t *testing.T) {
	pc := &fakePacketConn{
		packets: []fakePacket{
			{data: []byte("second"), addr: &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 2}},
		},
	}
	r := &replayPacketConn{
		PacketConn: pc,
		first:      []byte("first"),
		firstAddr:  &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1},
	}
	buf := make([]byte, 64)
	n, addr, err := r.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "first" || addr.String() != "127.0.0.1:1" {
		t.Fatalf("replay got %q %v err=%v", buf[:n], addr, err)
	}
	n, addr, err = r.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "second" || addr.String() != "127.0.0.1:2" {
		t.Fatalf("delegate got %q %v err=%v", buf[:n], addr, err)
	}
}

type fakePacket struct {
	data []byte
	addr net.Addr
}

type fakePacketConn struct {
	packets []fakePacket
	// net.PacketConn embedded via methods below; only ReadFrom is used.
}

func (c *fakePacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	if len(c.packets) == 0 {
		return 0, nil, io.EOF
	}
	p := c.packets[0]
	c.packets = c.packets[1:]
	return copy(b, p.data), p.addr, nil
}

func (c *fakePacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	return len(b), nil
}

func (c *fakePacketConn) Close() error                       { return nil }
func (c *fakePacketConn) LocalAddr() net.Addr                { return &net.UDPAddr{} }
func (c *fakePacketConn) RemoteAddr() net.Addr               { return &net.UDPAddr{} }
func (c *fakePacketConn) SetDeadline(t time.Time) error      { return nil }
func (c *fakePacketConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *fakePacketConn) SetWriteDeadline(t time.Time) error { return nil }

// TestEntrypointUDPHandleEcho is the end-to-end B-02 test: a UDP
// datagram (SOCKS5 header + payload) sent to the entrypoint UDP
// handler is forwarded through a fake tunnel (mux session) and the
// echo comes back as a UDP datagram.
func TestEntrypointUDPHandleEcho(t *testing.T) {
	// NewConnector uses logger.Default(); set a discard logger
	// for the test (SetDefault panics on nil, so no restore).
	logger.SetDefault(testLogger())

	nodeID := "test-node"
	tidBytes := uuid.New()
	tid := relay.NewTunnelID(tidBytes[:])

	// Fake tunnel: mux session pair over net.Pipe. The client
	// session feeds the entrypoint's connector pool; the server
	// session is the fake exit.
	pipeA, pipeB := net.Pipe()
	defer pipeA.Close()
	defer pipeB.Close()
	muxCfg := &mux.Config{Version: 2, KeepAliveDisabled: true}
	clientSession, err := mux.ClientSession(pipeA, muxCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()
	serverSession, err := mux.ServerSession(pipeB, muxCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()

	cidBytes := uuid.New()
	connectorID := relay.NewUDPConnectorID(cidBytes[:])
	connector := NewConnector(connectorID, tid, nodeID, clientSession, nil)
	pool := NewConnectorPool(nodeID)
	pool.Add(tid, connector, time.Minute)
	defer pool.Close()

	// Ingress: destination host 127.0.0.1 routes to this tunnel.
	ing := xingress.NewIngress(
		xingress.RulesOption([]*ingress.Rule{
			{Hostname: "127.0.0.1", Endpoint: tid.String()},
		}),
		xingress.LoggerOption(testLogger()),
	)
	ep := &entrypoint{
		node:    nodeID,
		service: "test",
		pool:    pool,
		ingress: ing,
		log:     testLogger(),
	}

	// Fake exit: accept the stream, read the relay Response
	// (local case), then echo length-prefixed datagrams.
	exitDone := make(chan struct{})
	go func() {
		defer close(exitDone)
		stream, err := serverSession.Accept()
		if err != nil {
			return
		}
		defer stream.Close()
		resp := relay.Response{}
		if _, err := resp.ReadFrom(stream); err != nil {
			t.Errorf("exit: read response: %v", err)
			return
		}
		if resp.Status != relay.StatusOK {
			t.Errorf("exit: response status %d", resp.Status)
			return
		}
		for {
			var lb [2]byte
			if _, err := io.ReadFull(stream, lb[:]); err != nil {
				return
			}
			dlen := int(binary.BigEndian.Uint16(lb[:]))
			data := make([]byte, dlen)
			if _, err := io.ReadFull(stream, data); err != nil {
				return
			}
			// Echo the frame back.
			binary.BigEndian.PutUint16(lb[:], uint16(dlen))
			if _, err := stream.Write(lb[:]); err != nil {
				return
			}
			if _, err := stream.Write(data); err != nil {
				return
			}
		}
	}()

	// Client side: a pipe standing in for one UDP client session.
	// The handler reads datagrams from it (SOCKS5 header format)
	// and writes replies back.
	clientEnd, handlerEnd := net.Pipe()
	defer clientEnd.Close()
	defer handlerEnd.Close()

	h := &entrypointUDPHandler{ep: ep}
	handleDone := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		handleDone <- h.Handle(ctx, handlerEnd)
	}()

	// Send one datagram: dest 127.0.0.1:18080, payload "hello-udp".
	dst := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 18080}
	dgram := buildSocksUDPDatagram(t, dst, []byte("hello-udp"))
	if _, err := clientEnd.Write(dgram); err != nil {
		t.Fatal(err)
	}

	// Read the echo reply (SOCKS5 header + payload) back. The
	// handler writes the header and the payload in two Writes,
	// so read the datagram via ReadFrom (which reassembles it
	// from the stream) rather than a single Read.
	_ = clientEnd.SetReadDeadline(time.Now().Add(5 * time.Second))
	replyAddr := gosocks5.Addr{}
	replyHeader := gosocks5.UDPHeader{Addr: &replyAddr}
	replyDgram := gosocks5.UDPDatagram{Header: &replyHeader, Data: make([]byte, 4096)}
	if _, err := replyDgram.ReadFrom(clientEnd); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	payload := replyDgram.Data
	raddr, err := net.ResolveUDPAddr("udp", replyAddr.String())
	if err != nil {
		t.Fatalf("parse reply addr: %v", err)
	}
	if string(payload) != "hello-udp" {
		t.Fatalf("reply payload = %q", payload)
	}
	if raddr.String() != dst.String() {
		t.Fatalf("reply addr = %v, want %v", raddr, dst)
	}

	cancel()
	// Run returns only on an endpoint error or close (not on ctx
	// cancel), so close the client session to unblock it.
	_ = clientEnd.Close()
	_ = handlerEnd.Close()
	select {
	case <-handleDone:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after cancel")
	}
	select {
	case <-exitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("fake exit did not return")
	}
}

// buildSocksUDPDatagram builds a relay-format UDP datagram:
// SOCKS5 header (RSV = payload length, FRAG = 0xff) + payload.
func buildSocksUDPDatagram(t *testing.T, dst *net.UDPAddr, payload []byte) []byte {
	t.Helper()
	socksAddr := gosocks5.Addr{}
	if err := socksAddr.ParseFrom(dst.String()); err != nil {
		t.Fatal(err)
	}
	dgram := gosocks5.UDPDatagram{
		Header: &gosocks5.UDPHeader{Addr: &socksAddr},
		Data:   payload,
	}
	dgram.Header.Rsv = uint16(len(payload))
	dgram.Header.Frag = 0xff
	var buf bytes.Buffer
	if _, err := dgram.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestInitEntrypointBindsTCPAndUDP verifies initEntrypoint creates
// both a TCP and a UDP entrypoint service on the same port (B-02).
func TestInitEntrypointBindsTCPAndUDP(t *testing.T) {
	// NewConnector uses logger.Default(); set a discard logger
	// for the test (SetDefault panics on nil, so no restore).
	logger.SetDefault(testLogger())

	// Find a free port first so TCP and UDP can share it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	entryAddr := "127.0.0.1:" + strconv.Itoa(port)

	h := NewHandler(
		handler.LoggerOption(testLogger()),
		handler.ServiceOption("test-tunnel"),
	)
	md := mdx.NewMetadata(map[string]any{
		"entrypoint": entryAddr,
	})
	if err := h.Init(md); err != nil {
		t.Fatalf("handler Init: %v", err)
	}
	th, ok := h.(*tunnelHandler)
	if !ok {
		t.Fatal("handler is not *tunnelHandler")
	}
	defer th.Close()

	if th.epSvc == nil {
		t.Fatal("TCP entrypoint service not created")
	}
	if th.epUDPSvc == nil {
		t.Fatal("UDP entrypoint service not created")
	}
	if th.epSvc.Addr().String() != entryAddr {
		t.Fatalf("TCP entrypoint addr = %s, want %s", th.epSvc.Addr(), entryAddr)
	}
	if th.epUDPSvc.Addr().String() != entryAddr {
		t.Fatalf("UDP entrypoint addr = %s, want %s", th.epUDPSvc.Addr(), entryAddr)
	}

	// TCP dial succeeds (listener is up).
	tcpConn, err := net.DialTimeout("tcp", entryAddr, time.Second)
	if err != nil {
		t.Fatalf("dial tcp entrypoint: %v", err)
	}
	tcpConn.Close()

	// A UDP datagram to the entry port is accepted (no ICMP port
	// unreachable on loopback, and the listener is bound). The
	// handler has no tunnel configured, so no reply is expected;
	// binding is the assertion.
	udpConn, err := net.DialTimeout("udp", entryAddr, time.Second)
	if err != nil {
		t.Fatalf("dial udp entrypoint: %v", err)
	}
	defer udpConn.Close()
	if _, err := udpConn.Write([]byte("ping")); err != nil {
		t.Fatalf("write udp entrypoint: %v", err)
	}
}
