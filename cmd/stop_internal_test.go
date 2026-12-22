package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/payday/pdtest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
)

// TestWhatIsNotGivenBackHoldsNoStop: what the server was built on is given
// back as the process goes, for [CloseGrace] at most -- a roster, or a
// database, that says nothing back holds no exit -- and what was not is said.
func TestWhatIsNotGivenBackHoldsNoStop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(never <-chan struct{}) error
		said  string
	}{
		{"given back", func(<-chan struct{}) error { return nil }, ""},
		{"refused", func(<-chan struct{}) error { return errors.New("no") }, "stopping: what the server was built on was not all given back"},
		{"not answered", func(never <-chan struct{}) error { <-never; return nil }, "stopping: what the server was built on is not given back yet, and is not waited for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			c := Config{}
			c.Db.Driver, c.Db.Dsn = pdtest.DB(t)
			c.Watch.Broker = "memory"
			s, err := Build(t.Context(), c)
			x.NoError(err)
			never := make(chan struct{})
			defer close(never)
			s.closeRoster = func() error { return tc.close(never) }

			var said bytes.Buffer
			ctx, stop := context.WithCancel(log.Into(t.Context(), slog.New(slog.NewTextHandler(&said, nil))))
			stop()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				s.CloseWithin(ctx)
			}()
			select {
			case <-ended:
			// Beside the grace, a busy machine's.
			case <-time.After(CloseGrace + 2*time.Second):
				x.FailNow("the exit waits on what is not given back")
			}
			x.Error(s.Db.PingContext(t.Context()), "and the pool was closed before it")
			if tc.said == "" {
				x.Empty(said.String())
				return
			}
			x.Equal(1, bytes.Count(said.Bytes(), []byte("stopping:")), said.String())
			x.Contains(said.String(), tc.said)
		})
	}
}

// TestTheTapRefusesOnlyWhatNoListenerHadTaken: asked by itself, because which
// calls gRPC asks it of is gRPC's to change, and did in 1.86.
func TestTheTapRefusesOnlyWhatNoListenerHadTaken(t *testing.T) {
	x := require.New(t)

	serving, end := context.WithCancel(t.Context())
	defer end()
	asked := refuseOnceStopped(serving)
	own := t.Context()
	// As net/http marks the context of every request it serves.
	taken := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{})

	for _, ctx := range []context.Context{own, taken} {
		got, err := asked(ctx, &tap.Info{})
		x.NoError(err, "refused before the stop")
		x.Equal(ctx, got)
	}

	end()
	_, err := asked(own, &tap.Info{})
	x.Equal(codes.Unavailable, status.Code(err), "a new call was taken by a server that is stopping")
	got, err := asked(taken, &tap.Info{})
	x.NoError(err, "a call the HTTP listener had taken was refused")
	x.Equal(taken, got)
}

// goodbye is a listener whose connections do not close until `free` is: one over
// TLS says goodbye before it closes, and to a client that has stopped reading
// that is five seconds, for each of them in turn.
type goodbye struct {
	net.Listener
	free <-chan struct{}
}

type goodbyeConn struct {
	net.Conn
	free <-chan struct{}
}

func (l goodbye) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}

	return goodbyeConn{c, l.free}, nil
}

func (c goodbyeConn) Close() error {
	<-c.free
	return c.Conn.Close()
}

// TestAConnectionThatDoesNotCloseHoldsNoDrain: the HTTP listener's half of a
// stop is over with its grace, whether what does not close is a connection with
// a call on it, which is cut, or one with none, which is closed as the drain
// begins.
func TestAConnectionThatDoesNotCloseHoldsNoDrain(t *testing.T) {
	const patience = 200 * time.Millisecond

	for _, tc := range []struct {
		name string
		path string
	}{
		{"with a call on it", "/held"},
		{"with none", "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			l, err := net.Listen("tcp", "127.0.0.1:0")
			x.NoError(err)
			free := make(chan struct{})
			t.Cleanup(func() { close(free) })
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_ = http.NewResponseController(w).Flush()
				if r.URL.Path == "/held" {
					<-free
				}
			})}
			go srv.Serve(goodbye{l, free})

			client := &http.Client{Transport: &http.Transport{}}
			res, err := client.Get("http://" + l.Addr().String() + tc.path)
			x.NoError(err)
			defer res.Body.Close()
			if tc.path == "/" {
				_, err = io.Copy(io.Discard, res.Body)
				x.NoError(err)
			}

			grace, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			answered := make(chan bool, 1)
			go func() { answered <- DrainHttp(grace, srv) }()
			select {
			case v := <-answered:
				x.False(v, "it was left open, and that is not said")
			// Beside the grace, a busy machine's.
			case <-time.After(patience + 2*time.Second):
				x.FailNow("the stop waits on a connection that does not close")
			}
		})
	}
}

// TestWhatTheDrainLeavesIsCut: a request that is not answered within the grace
// loses its connection, and so its context ends. gRPC's own stop cuts the calls
// the HTTP listener handed it; the merchant's webhooks reach no gRPC server, and
// this is what ends those.
func TestWhatTheDrainLeavesIsCut(t *testing.T) {
	x := require.New(t)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	held, cut := make(chan struct{}), make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(held)
		<-r.Context().Done()
		close(cut)
	})}
	go srv.Serve(l)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+l.Addr().String(), nil)
	x.NoError(err)
	go func() {
		if res, err := (&http.Client{Transport: &http.Transport{}}).Do(req); err == nil {
			res.Body.Close()
		}
	}()
	<-held

	grace, done := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer done()
	x.False(DrainHttp(grace, srv), "it was cut, and that is not said")
	select {
	case <-cut:
	case <-time.After(2 * time.Second):
		x.FailNow("the request was left open")
	}
}
