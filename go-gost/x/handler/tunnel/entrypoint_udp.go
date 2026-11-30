package tunnel

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"

	"github.com/go-gost/core/bypass"
	"github.com/go-gost/core/handler"
	md "github.com/go-gost/core/metadata"
	"github.com/go-gost/relay"
	"github.com/go-gost/x/internal/net/udp"
	relay_util "github.com/go-gost/x/internal/util/relay"
	"github.com/go-gost/x/internal/util/socks"
)

// entrypointUDPHandler serves one UDP client session of the tunnel
// entrypoint (one conn per client from the UDP listener). Datagrams
// arrive in the relay UDP format — a SOCKS5 UDP header carrying the
// destination, followed by the payload — and are forwarded through
// the tunnel as length-prefixed frames, out as UDP at the exit.
// (B-02: the tunnel entry previously listened on TCP only, so a
// native UDP client got no service at all.)
type entrypointUDPHandler struct {
	ep     *entrypoint
	bypass bypass.Bypass
}

func (h *entrypointUDPHandler) Init(md md.Metadata) error {
	return nil
}

func (h *entrypointUDPHandler) Handle(ctx context.Context, conn net.Conn, opts ...handler.HandleOption) error {
	log := h.ep.log.WithFields(map[string]any{
		"remote":  conn.RemoteAddr().String(),
		"local":   conn.LocalAddr().String(),
		"network": "udp",
	})

	// Client-facing PacketConn: ReadFrom parses the SOCKS5 UDP
	// header to yield the destination; WriteTo prepends it and
	// sends the reply back to this client.
	pc1 := socks.UDPTunServerConn(conn)

	// The destination is needed before the tunnel can be dialed,
	// so read the first datagram up front and replay it to the
	// relay below.
	buf := make([]byte, udp.MaxDatagramSize)
	n, dstAddr, err := pc1.ReadFrom(buf)
	if err != nil {
		return err
	}
	first := make([]byte, n)
	copy(first, buf[:n])

	cc, err := h.ep.dialUDP(ctx, conn.RemoteAddr().String(), dstAddr.String())
	if err != nil {
		log.Errorf("dial udp %s: %v", dstAddr, err)
		return err
	}
	defer cc.Close()

	// Tunnel-facing PacketConn: the stream carries 2-byte
	// length-prefixed frames, each a SOCKS5-header datagram
	// (the format the far end's bind listener reads).
	pc2 := relay_util.UDPTunClientPacketConn(&frameConn{Conn: cc})

	replay := &replayPacketConn{
		PacketConn: pc1,
		first:      first,
		firstAddr:  dstAddr,
	}
	r := udp.NewRelay(replay, pc2).
		WithBypass(h.bypass).
		WithLogger(log)

	t := time.Now()
	log.Debugf("%s <-> %s (udp)", conn.RemoteAddr(), dstAddr)
	err = r.Run(ctx)
	log.WithFields(map[string]any{
		"duration": time.Since(t),
	}).Debugf("%s >-< %s (udp)", conn.RemoteAddr(), dstAddr)
	return err
}

// dialUDP dials a UDP connector for dstAddr through the tunnel that
// serves it (ingress lookup, like dial), and performs the relay
// handshake the far end expects on the stream before any datagram:
// a relay Response when the exit is local (pool path — the far
// end's bind listener reads it off the stream), a relay CONNECT
// request when it is remote (SD path — the far end's tunnel
// handler reads it). The returned stream is ready for
// length-prefixed UDP datagrams.
func (ep *entrypoint) dialUDP(ctx context.Context, srcAddr, dstAddr string) (net.Conn, error) {
	var tunnelID relay.TunnelID
	if ep.ingress != nil {
		host, _, _ := net.SplitHostPort(dstAddr)
		if rule := ep.ingress.GetRule(ctx, host); rule != nil {
			tunnelID = parseTunnelID(rule.Endpoint)
		}
	}
	if tunnelID.IsZero() {
		return nil, fmt.Errorf("%w %s", ErrTunnelRoute, dstAddr)
	}
	if tunnelID.IsPrivate() {
		return nil, fmt.Errorf("%w: tunnel %s is private for host %s", ErrPrivateTunnel, tunnelID, dstAddr)
	}

	d := &Dialer{
		node:    ep.node,
		pool:    ep.pool,
		sd:      ep.sd,
		retry:   3,
		timeout: 15 * time.Second,
		log:     ep.log,
	}
	conn, node, _, err := d.Dial(ctx, "udp", tunnelID.String())
	if err != nil {
		return nil, err
	}

	if node == ep.node {
		// Local exit (pool path): the far end's bind listener
		// reads a relay Response ("second reply") off the stream.
		resp := &relay.Response{
			Version: relay.Version1,
			Status:  relay.StatusOK,
		}
		af := &relay.AddrFeature{}
		af.ParseFrom(srcAddr)
		resp.Features = append(resp.Features, af) // src address
		af = &relay.AddrFeature{}
		af.ParseFrom(dstAddr)
		resp.Features = append(resp.Features, af) // dst address
		if _, err := resp.WriteTo(conn); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}

	// Remote exit (SD path): the far end's tunnel handler reads a
	// relay CONNECT request.
	req := relay.Request{
		Version: relay.Version1,
		Cmd:     relay.CmdConnect | relay.FUDP,
	}
	req.Features = append(req.Features, &relay.NetworkFeature{
		Network: relay.NetworkUDP,
	})
	af := &relay.AddrFeature{}
	af.ParseFrom(srcAddr)
	req.Features = append(req.Features, af) // src address
	af = &relay.AddrFeature{}
	af.ParseFrom(dstAddr)
	req.Features = append(req.Features, af) // dst address
	req.Features = append(req.Features, &relay.TunnelFeature{
		ID: tunnelID,
	})
	if _, err := req.WriteTo(conn); err != nil {
		conn.Close()
		return nil, err
	}
	resp := relay.Response{}
	if _, err := resp.ReadFrom(conn); err != nil {
		conn.Close()
		return nil, err
	}
	if resp.Status != relay.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("tunnel udp connect %s: %d", dstAddr, resp.Status)
	}
	return conn, nil
}

// frameConn adapts a byte-stream conn to the tunnel UDP stream
// framing: each datagram is a 2-byte big-endian length prefix
// followed by the datagram bytes (mirror of connector/tunnel
// udpConn, the format the far end's bind listener reads). A short
// read keeps the remainder for the next Read instead of discarding
// it, so stream-style header parsing cannot lose a datagram tail
// (F-UDP-2).
type frameConn struct {
	net.Conn
	rbuf []byte
}

func (c *frameConn) Read(b []byte) (int, error) {
	if len(c.rbuf) > 0 {
		n := copy(b, c.rbuf)
		c.rbuf = c.rbuf[n:]
		return n, nil
	}

	var bb [2]byte
	if _, err := io.ReadFull(c.Conn, bb[:]); err != nil {
		return 0, err
	}
	dlen := int(binary.BigEndian.Uint16(bb[:]))
	if len(b) >= dlen {
		return io.ReadFull(c.Conn, b[:dlen])
	}

	buf := make([]byte, dlen)
	if _, err := io.ReadFull(c.Conn, buf); err != nil {
		return 0, err
	}
	n := copy(b, buf)
	c.rbuf = append(c.rbuf, buf[n:dlen]...)
	return n, nil
}

func (c *frameConn) Write(b []byte) (int, error) {
	if len(b) > math.MaxUint16 {
		return 0, errors.New("write: data maximum exceeded")
	}
	var bb [2]byte
	binary.BigEndian.PutUint16(bb[:], uint16(len(b)))
	if _, err := c.Conn.Write(bb[:]); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

// replayPacketConn replays one datagram (the first one, already
// read to learn the destination) before delegating to the wrapped
// PacketConn.
type replayPacketConn struct {
	net.PacketConn
	first     []byte
	firstAddr net.Addr
	used      bool
}

func (c *replayPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	if !c.used {
		c.used = true
		n := copy(b, c.first)
		return n, c.firstAddr, nil
	}
	return c.PacketConn.ReadFrom(b)
}
