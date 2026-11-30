package wrapper

import (
	"errors"
	"net"
	"syscall"

	limiter "github.com/go-gost/core/limiter/conn"
	"github.com/go-gost/core/metadata"
)

var (
	errUnsupport = errors.New("unsupported operation")
)

// serverConn is a server side Conn with metrics supported.
type serverConn struct {
	net.Conn
	limiter limiter.Limiter
}

func WrapConn(limiter limiter.Limiter, c net.Conn) net.Conn {
	if limiter == nil {
		return c
	}
	return &serverConn{
		Conn:    c,
		limiter: limiter,
	}
}

func (c *serverConn) SyscallConn() (rc syscall.RawConn, err error) {
	if sc, ok := c.Conn.(syscall.Conn); ok {
		rc, err = sc.SyscallConn()
		return
	}
	err = errUnsupport
	return
}

// CloseWrite forwards a half-close to the wrapped conn when it
// supports one (B-03). Without it, Transport's half-close
// propagation silently no-ops on every session behind this
// wrapper: the peer never learns the stream ended and parks on
// Read (the SNI mux plain-TCP fallback stalls on it).
func (c *serverConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errUnsupport
}

// CloseRead forwards a half-close-read to the wrapped conn when it
// supports one.
func (c *serverConn) CloseRead() error {
	if cr, ok := c.Conn.(interface{ CloseRead() error }); ok {
		return cr.CloseRead()
	}
	return errUnsupport
}

// Raw returns the underlying connection (R18-C5-01): it lets the
// service layer reach the proxyproto.Conn underneath the wrapper
// chain to record the raw peer (PeerIP) for the connection log,
// without the wrappers having to know about PROXY at all.
func (c *serverConn) Raw() net.Conn {
	if r, ok := c.Conn.(interface{ Raw() net.Conn }); ok {
		return r.Raw()
	}
	return c.Conn
}

func (c *serverConn) Close() error {
	c.limiter.Allow(-1)
	return c.Conn.Close()
}

func (c *serverConn) Metadata() metadata.Metadata {
	if md, ok := c.Conn.(metadata.Metadatable); ok {
		return md.Metadata()
	}
	return nil
}
