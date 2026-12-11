package dockerproxy

import (
	"net"
	"sync"

	"github.com/psyb0t/ctxerrors"
)

// limitListener accepts at most a fixed number of live connections. Accept
// blocks while the limit is reached, so the extra clients wait in the
// kernel's accept queue and hold no descriptor of the controller's.
type limitListener struct {
	net.Listener

	slots     chan struct{}
	closeOnce sync.Once
	done      chan struct{}
}

func newLimitListener(listener net.Listener, limit int) *limitListener {
	return &limitListener{
		Listener: listener,
		slots:    make(chan struct{}, limit),
		done:     make(chan struct{}),
	}
}

// Accept returns the listener's errors as they are: http.Server inspects them
// for temporary failures and for a closed listener.
func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}

	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.slots

		//nolint:wrapcheck // The net.Listener contract; see Accept.
		return nil, err
	}

	return &limitConn{Conn: conn, release: l.release}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })

	if err := l.Listener.Close(); err != nil {
		return ctxerrors.Wrap(err, "close the Docker proxy listener")
	}

	return nil
}

func (l *limitListener) release() { <-l.slots }

// limitConn gives its slot back exactly once, however often it is closed.
type limitConn struct {
	net.Conn

	releaseOnce sync.Once
	release     func()
}

func (c *limitConn) Close() error {
	c.releaseOnce.Do(c.release)

	if err := c.Conn.Close(); err != nil {
		return ctxerrors.Wrap(err, "close a Docker proxy connection")
	}

	return nil
}
