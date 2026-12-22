package cmd_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	levyan "github.com/lesomnus/levyan"
	levyanv1 "github.com/lesomnus/levyan/api/levyan/v1"
	"github.com/lesomnus/levyan/cli"
	"github.com/lesomnus/levyan/cmd"
	"github.com/lesomnus/levyan/internal/levyantest"
	"github.com/lesomnus/levyan/server/pd"
)

// What a stop is: what [cmd.Server.Serve] does once its context is done, with
// the door `levyan serve` puts on the server (`cli.Front`) and on both of its
// listeners. The cases are those of payday's app template, which this stop is
// the one of.

// stopping is a levyan served by [cmd.Server.Serve], with a product to call it.
type stopping struct {
	*levyantest.World
	token string

	grpcAt string
	httpAt string
	conn   *grpc.ClientConn

	// A call that says `x-hold` says so on `held` and waits for `release`,
	// inside the server's own chain, whichever way it came in.
	held    chan struct{}
	release func()

	stop   func()
	served chan error
	said   *stopLog
}

// stopLog keeps what the server logged, and says where its HTTP listener is,
// which is said in the log and nowhere else.
//
// It drops what it is handed with a context that is done, as an exporter that
// sends each record as it is made does (`sending_queue: {enabled: false}`): a
// line of the stop's own that is in here is one such a deployment is told.
type stopLog struct {
	at chan string

	mu    sync.Mutex
	lines []string

	// What the line that a stop began waits for, where it is not nil.
	collector func()
}

func (h *stopLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *stopLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *stopLog) WithGroup(string) slog.Handler            { return h }

func (h *stopLog) Handle(ctx context.Context, r slog.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	h.mu.Lock()
	h.lines = append(h.lines, r.Message)
	wait := h.collector
	h.mu.Unlock()
	if wait != nil && strings.HasPrefix(r.Message, saidStopping) {
		wait()
	}
	if r.Message == "http" && h.at != nil {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "addr" {
				h.at <- a.Value.String()
			}
			return true
		})
	}

	return nil
}

// about is how many lines begin with `what`.
func (h *stopLog) about(what string) int {
	h.mu.Lock()
	defer h.mu.Unlock()

	n := 0
	for _, v := range h.lines {
		if strings.HasPrefix(v, what) {
			n++
		}
	}

	return n
}

const (
	saidStopping = "stopping: what is being answered"
	saidCut      = "stopping: the grace ran out"
	saidLost     = "access: the record waiting to be written was lost"
	saidLoop     = "stopping: a loop has not ended"
)

// stuck is a listener whose connections do not close until `free` is, and which
// is a moment in saying that it was closed itself.
//
// The first is a TLS connection to a client that has stopped reading, for good
// where that is five seconds each: closing one says goodbye first. The second is
// only the scheduler's, and here so that it is not left to it: gRPC's `Serve`
// waits for its `Stop` where the stop had begun by the time it looks.
type stuck struct {
	net.Listener
	free <-chan struct{}
}

type stuckConn struct {
	net.Conn
	free <-chan struct{}
}

func (l stuck) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		time.Sleep(100 * time.Millisecond)
		return nil, err
	}

	return stuckConn{c, l.free}, nil
}

func (c stuckConn) Close() error {
	<-c.free
	return c.Conn.Close()
}

// serveToStop serves a levyan until its `stop` is called. `deaf` is a held call
// that does not look at its context, which nothing can end. `on` is what the
// gRPC listener is put behind.
func serveToStop(t *testing.T, deaf bool, on ...func(net.Listener) net.Listener) *stopping {
	t.Helper()
	x := require.New(t)
	w := levyantest.New(t)
	token, _ := w.Key(w.Product("loft"), "loft-prod", nil)

	leave := make(chan struct{})
	v := &stopping{
		World:   w,
		token:   token,
		held:    make(chan struct{}, 2),
		release: sync.OnceFunc(func() { close(leave) }),
		served:  make(chan error, 1),
	}
	t.Cleanup(v.release)

	cli.Front(w.S)
	door := w.S.Auth
	w.S.Auth = auth.HandlerFunc(func(ctx context.Context) (auth.Identity, error) {
		if md, _ := metadata.FromIncomingContext(ctx); len(md.Get("x-hold")) > 0 {
			gone := ctx.Done()
			if deaf {
				gone = nil
			}
			v.held <- struct{}{}
			select {
			case <-leave:
			case <-gone:
			}
		}

		return door.Handle(ctx)
	})

	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	v.grpcAt = l.Addr().String()
	for _, f := range on {
		l = f(l)
	}

	// A context of its own: ending it is the stop, and no client's call is
	// made with it.
	v.said = &stopLog{at: make(chan string, 1)}
	sctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(v.said)))
	t.Cleanup(stop)
	v.stop = stop

	c := w.C
	c.Server.Http = config.HttpConfig{Addr: "127.0.0.1:0", AllowWeb: true}
	go func() { v.served <- w.S.Serve(sctx, c, l) }()

	select {
	case v.httpAt = <-v.said.at:
	case err := <-v.served:
		x.FailNow("the server did not come up", "%v", err)
	}

	v.conn = v.dial(t)

	return v
}

func (v *stopping) dial(t *testing.T) *grpc.ClientConn {
	t.Helper()

	conn, err := grpc.NewClient(v.grpcAt, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	return conn
}

// stopSlack is what a busy machine is given beside what levyan states: the
// limit is a sum of timers, and between one firing and the next goroutine being
// run there is nothing but the scheduler.
const stopSlack = 2 * time.Second

// ended is what Serve returned, and a failure if it has not by the longest
// levyan says it takes. `cut` is whether the grace is to have run out on
// something, which the log says when it has and only then.
func (v *stopping) ended(t *testing.T, cut bool) {
	t.Helper()

	select {
	case err := <-v.served:
		require.NoError(t, err, "a stop that was asked for is not a failure")
	case <-time.After(cmd.ShutdownLimit + stopSlack):
		require.FailNow(t, "the server was told to stop, and takes longer than it says it does")
	}

	require.Equal(t, 1, v.said.about(saidStopping), "the log does not say once that a stop began")
	if cut {
		require.Equal(t, 1, v.said.about(saidCut), "something was cut, and the log does not say so once")
	} else {
		require.Zero(t, v.said.about(saidCut), "everything was answered, and the log says something was cut")
	}
}

// get asks over `conn` who the product is.
func (v *stopping) get(ctx context.Context, conn *grpc.ClientConn) error {
	_, err := levyanv1.NewPriceBookServiceClient(conn).GetProduct(levyantest.As(ctx, v.token), &levyanv1.GetProductRequest{})

	return err
}

// post makes a call of `method` through the HTTP listener.
func (v *stopping) post(ctx context.Context, method string, contentType string, body []byte, hold bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+v.httpAt+method, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Authorization", "Bearer "+v.token)
	if hold {
		req.Header.Set("X-Hold", "1")
	}

	// A connection of its own, so that nothing is asked over one that another
	// call left open.
	return (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
}

// The two ways into the server, each with a call that is held in it: one that
// is answered, and one whose row waits on the access record -- a product asking
// for a billing account by the generated service, which is nobody's, and whose
// refusal is a row that says whose data was asked for.
var stopWays = []struct {
	name     string
	answer   func(v *stopping, ctx context.Context) error
	recorded func(v *stopping, ctx context.Context, account pdid.Id) error
}{
	{
		"over gRPC",
		func(v *stopping, ctx context.Context) error {
			return v.get(metadata.AppendToOutgoingContext(ctx, "x-hold", "1"), v.conn)
		},
		func(v *stopping, ctx context.Context, account pdid.Id) error {
			_, err := levyan.NewBillingAccountServiceClient(v.conn).Get(
				metadata.AppendToOutgoingContext(levyantest.As(ctx, v.token), "x-hold", "1"),
				levyan.BillingAccountGetById(account.Bytes()))
			if status.Code(err) != codes.PermissionDenied {
				return fmt.Errorf("not the answer levyan gives: %w", err)
			}
			return nil
		},
	},
	{
		"through the HTTP listener",
		func(v *stopping, ctx context.Context) error {
			return v.posted(ctx, levyanv1.PriceBookService_GetProduct_FullMethodName, "{}", http.StatusOK)
		},
		func(v *stopping, ctx context.Context, account pdid.Id) error {
			body, err := protojson.Marshal(levyan.BillingAccountGetById(account.Bytes()))
			if err != nil {
				return err
			}
			return v.posted(ctx, levyan.BillingAccountService_Get_FullMethodName, string(body), http.StatusForbidden)
		},
	},
}

// posted is a held call through the HTTP listener, which has to be answered
// `code`.
func (v *stopping) posted(ctx context.Context, method string, body string, code int) error {
	res, err := v.post(ctx, method, "application/json", []byte(body), true)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != code {
		return fmt.Errorf("answered %d: %s", res.StatusCode, b)
	}

	return nil
}

// refuses waits until nothing answers at `addr`.
func refuses(t *testing.T, addr string, why string) {
	t.Helper()

	require.Eventually(t, func() bool {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			return true
		}
		c.Close()

		return false
	}, cmd.ShutdownGrace/2, 5*time.Millisecond, why)
}

// TestEverythingAStopTakesFitsWhatStopsIt: `docker stop` kills ten seconds
// after it asks, so what levyan does on its way out -- [cmd.Server.Serve]'s
// three parts, what it was built on given back, and the telemetry's last batch
// -- adds up to less. And the reference deployment gives it that at least.
//
// Raising one of them is what brings anybody here. A process killed part way
// does not write what it had left or say what it lost, so what one part gains
// another gives up.
func TestEverythingAStopTakesFitsWhatStopsIt(t *testing.T) {
	x := require.New(t)

	x.Equal(cmd.ShutdownGrace+cmd.CutGrace+cmd.LastWrite, cmd.ShutdownLimit, "a part of what Serve does is not in the sum")
	x.Equal(cmd.ShutdownLimit+cmd.CloseGrace+cmd.TelemetryGrace, cmd.StopLimit, "a part of the stop is not in the sum")
	x.Less(cmd.StopLimit, 10*time.Second, "docker stop kills first")

	b, err := os.ReadFile("../deploy/k8s/levyan.yaml")
	x.NoError(err)
	d := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var v struct {
			Kind string
			Spec struct {
				Template struct {
					Spec struct {
						TerminationGracePeriodSeconds *int `yaml:"terminationGracePeriodSeconds"`
					}
				}
			}
		}
		err := d.Decode(&v)
		x.False(errors.Is(err, io.EOF), "the reference deployment has no Deployment")
		x.NoError(err)
		if v.Kind != "Deployment" {
			continue
		}

		// Kubernetes' own, where the manifest says none.
		given := 30 * time.Second
		if n := v.Spec.Template.Spec.TerminationGracePeriodSeconds; n != nil {
			given = time.Duration(*n) * time.Second
		}
		x.Greater(given, cmd.StopLimit, "Kubernetes kills first")
		return
	}
}

// TestACallBeingAnsweredWhenTheServerStopsIsAnsweredAndRecorded: a call that is
// in a handler when the stop begins is answered, whichever listener it came in
// by, and what waits on the access record of one is there once Serve has
// returned.
//
// Nothing runs the record's own loop here, so a row that is there is one Serve
// wrote after the call was answered. That is also the case the loop cannot
// cover: it writes for the last time as the stop begins.
func TestACallBeingAnsweredWhenTheServerStopsIsAnsweredAndRecorded(t *testing.T) {
	for _, way := range stopWays {
		t.Run(way.name, func(t *testing.T) {
			x := require.New(t)
			v := serveToStop(t, false)
			account := pdid.New(pd.BillingAccountDomain)

			answered, recorded := make(chan error, 1), make(chan error, 1)
			go func() { answered <- way.answer(v, t.Context()) }()
			go func() { recorded <- way.recorded(v, t.Context(), account) }()
			<-v.held
			<-v.held

			v.stop()
			refuses(t, v.grpcAt, "the stop never began")

			n, err := v.S.Ent.Access.Query().Count(t.Context())
			x.NoError(err)
			x.Zero(n, "something was recorded before the call was answered, so this proves nothing")

			v.release()
			x.NoError(<-answered, "the call was cut")
			x.NoError(<-recorded, "the call was cut")
			v.ended(t, false)

			rows, err := v.S.Ent.Access.Query().All(t.Context())
			x.NoError(err)
			x.Len(rows, 1, "the call was answered and is not on the record")
			x.Equal(levyan.BillingAccountService_Get_FullMethodName, rows[0].Action)
		})
	}
}

// TestAServerThatIsStoppingTakesNoNewCall: neither listener takes a connection
// once the stop has begun, and a connection that was already open gets no new
// call through, for as long as a call that came in before it keeps the server
// up -- whichever listener that one is on.
func TestAServerThatIsStoppingTakesNoNewCall(t *testing.T) {
	for _, way := range stopWays {
		t.Run("with one held "+way.name, func(t *testing.T) {
			x := require.New(t)
			v := serveToStop(t, false)
			x.NoError(v.get(t.Context(), v.conn), "the connection is open before the stop")

			// One of the HTTP listener's that has said nothing yet, and was
			// taken before the held call's, since they are taken in turn.
			quiet, err := net.Dial("tcp", v.httpAt)
			x.NoError(err)
			defer quiet.Close()
			x.NoError(v.asks(t.Context()))

			answered := make(chan error, 1)
			go func() { answered <- way.answer(v, t.Context()) }()
			<-v.held

			v.stop()
			err = v.get(t.Context(), v.conn)
			x.Equal(codes.Unavailable, status.Code(err), "a connection that was open made a new call: %v", err)

			refuses(t, v.grpcAt, "the gRPC listener goes on taking connections")
			refuses(t, v.httpAt, "the HTTP listener goes on taking connections")

			_, err = fmt.Fprintf(quiet, "POST %s HTTP/1.1\r\nHost: levyan\r\nAuthorization: Bearer %s\r\n"+
				"Content-Type: application/json\r\nConnect-Protocol-Version: 1\r\nContent-Length: 2\r\n\r\n{}",
				levyanv1.PriceBookService_GetProduct_FullMethodName, v.token)
			x.NoError(err)
			x.NoError(quiet.SetReadDeadline(time.Now().Add(cmd.ShutdownGrace)))
			said, _ := io.ReadAll(quiet)
			x.Empty(string(said), "a connection that had said nothing made a new call")

			// And the server was up through all of that.
			select {
			case <-v.served:
				x.FailNow("the server had stopped, so this proves nothing about one that is stopping")
			default:
			}

			v.release()
			x.NoError(<-answered)
			v.ended(t, false)
		})
	}
}

// TestACallTheHttpListenerHadTakenIsAnswered: a request that is on its way in
// when the stop begins -- its headers here, its body not -- is one the HTTP
// listener waits for, and the gRPC server behind it answers it though it takes
// no new call of its own. The two meet once the body is here: gRPC asks its tap
// of such a call too since 1.86, and a tap that did not tell the two apart
// refused it.
func TestACallTheHttpListenerHadTakenIsAnswered(t *testing.T) {
	x := require.New(t)
	v := serveToStop(t, false)

	c, err := net.Dial("tcp", v.httpAt)
	x.NoError(err)
	defer c.Close()
	_, err = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: levyan\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nConnect-Protocol-Version: 1\r\nContent-Length: 2\r\n\r\n{",
		levyanv1.PriceBookService_GetProduct_FullMethodName, v.token)
	x.NoError(err)

	// Taken by the listener before the stop, which nothing on it can say: a
	// connection made after it is answered, and they are taken in turn.
	x.NoError(v.asks(t.Context()))

	v.stop()
	refuses(t, v.httpAt, "the stop never began")

	_, err = io.WriteString(c, "}")
	x.NoError(err)
	x.NoError(c.SetReadDeadline(time.Now().Add(cmd.ShutdownGrace)))
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	x.NoError(err, "the call was cut")
	defer res.Body.Close()
	said, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusOK, res.StatusCode, "%s", said)
	v.ended(t, false)
}

// TestALineThatWaitsTakesNothingFromWhatIsBeingAnswered: the line that says a
// stop began may have to wait on its collector, for longer than the whole grace,
// and what is being answered has its grace all the same.
//
// The call is finished a moment after the line has returned and not at once: a
// grace that the line had used up would have cut it by then.
func TestALineThatWaitsTakesNothingFromWhatIsBeingAnswered(t *testing.T) {
	x := require.New(t)
	v := serveToStop(t, false)
	t.Parallel()

	returned := make(chan struct{})
	v.said.mu.Lock()
	v.said.collector = func() {
		defer close(returned)
		time.Sleep(cmd.ShutdownGrace + 200*time.Millisecond)
	}
	v.said.mu.Unlock()

	c, err := net.Dial("tcp", v.httpAt)
	x.NoError(err)
	defer c.Close()
	_, err = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: levyan\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nConnect-Protocol-Version: 1\r\nContent-Length: 2\r\n\r\n{",
		levyanv1.PriceBookService_GetProduct_FullMethodName, v.token)
	x.NoError(err)
	// Taken before the stop, as in the test above.
	x.NoError(v.asks(t.Context()))

	v.stop()
	<-returned
	time.Sleep(500 * time.Millisecond)

	_, err = io.WriteString(c, "}")
	x.NoError(err)
	x.NoError(c.SetReadDeadline(time.Now().Add(cmd.ShutdownGrace)))
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	x.NoError(err, "the call was cut")
	defer res.Body.Close()
	said, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusOK, res.StatusCode, "%s", said)
	v.ended(t, false)
}

// asks is a call through the HTTP listener that nothing holds.
func (v *stopping) asks(ctx context.Context) error {
	res, err := v.post(ctx, levyanv1.PriceBookService_GetProduct_FullMethodName, "application/json", []byte("{}"), false)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %d", res.StatusCode)
	}

	return nil
}

// TestAStopEndsWhateverIsOpen: Serve returns within the grace with something
// open that would keep it for good.
//
// Each of these takes the whole grace, which is what it is about, so they are
// run beside each other: the longest of them for the six. Each is brought up
// before it steps aside, because two migrations in one process share what ent
// generated of the tables, and write to it.
func TestAStopEndsWhateverIsOpen(t *testing.T) {
	// watch opens a product's stream of its grants over gRPC and is closed
	// when it ends.
	watch := func(t *testing.T, v *stopping) <-chan struct{} {
		t.Helper()
		x := require.New(t)

		out, err := pdpb.NewGrantServiceClient(v.conn).Watch(levyantest.As(t.Context(), v.token), &pdpb.GrantWatchRequest{})
		x.NoError(err)
		_, err = out.Recv()
		x.NoError(err, "the watch never started, so this proves nothing")

		cut := make(chan struct{})
		go func() {
			defer close(cut)
			for {
				if _, err := out.Recv(); err != nil {
					return
				}
			}
		}()

		return cut
	}
	isCut := func(t *testing.T, cut <-chan struct{}) {
		t.Helper()

		select {
		case <-cut:
		case <-time.After(cmd.ShutdownGrace):
			require.FailNow(t, "the server returned and left the stream open")
		}
	}

	t.Run("a watch over gRPC", func(t *testing.T) {
		v := serveToStop(t, false)
		t.Parallel()

		cut := watch(t, v)
		v.stop()
		v.ended(t, true)
		isCut(t, cut)
	})

	t.Run("a watch through the HTTP listener", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, false)
		t.Parallel()

		msg := []byte("{}")
		body := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg)))
		res, err := v.post(t.Context(), pdpb.GrantService_Watch_FullMethodName, "application/connect+json", append(body, msg...), false)
		x.NoError(err)
		defer res.Body.Close()

		head := make([]byte, 5)
		_, err = io.ReadFull(res.Body, head)
		x.NoError(err)
		first := make([]byte, binary.BigEndian.Uint32(head[1:]))
		_, err = io.ReadFull(res.Body, first)
		x.NoError(err)
		x.Zero(head[0], "the watch ended as it began, so this proves nothing: %s", first)

		cut := make(chan struct{})
		go func() {
			defer close(cut)
			_, _ = io.Copy(io.Discard, res.Body)
		}()

		v.stop()
		v.ended(t, true)
		isCut(t, cut)
	})

	t.Run("a call that does not look at its context", func(t *testing.T) {
		v := serveToStop(t, true)
		t.Parallel()

		go func() { _ = stopWays[0].answer(v, t.Context()) }()
		<-v.held

		v.stop()
		v.ended(t, true)
	})

	// The longest there is: the whole grace, all of what a cut call is given,
	// and a last write that is given up. The store looks at its context, as a
	// database's driver does, and answers nothing else.
	t.Run("a call that does not look at its context, and a store that does not answer", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, true)
		v.S.Access.Sink = func(ctx context.Context, _ []access.Record) error {
			<-ctx.Done()
			return ctx.Err()
		}
		t.Parallel()

		v.S.Access.Queue(access.Record{Id: pdid.New(pd.AccessDomain)})
		go func() { _ = stopWays[0].answer(v, t.Context()) }()
		<-v.held

		v.stop()
		v.ended(t, true)
		x.Equal(1, v.said.about(saidLost), "the record was lost and the log does not say so")
	})

	t.Run("a connection that does not close", func(t *testing.T) {
		free := make(chan struct{})
		t.Cleanup(func() { close(free) })
		v := serveToStop(t, false, func(l net.Listener) net.Listener { return stuck{l, free} })
		t.Parallel()

		watch(t, v)
		v.stop()
		v.ended(t, true)
	})

	// gRPC waits for one of these before it looks at anything else, in its
	// hard stop too, so the stream beside it is what would be left open.
	t.Run("a connection that never said anything", func(t *testing.T) {
		x := require.New(t)
		v := serveToStop(t, false)
		t.Parallel()

		cut := watch(t, v)
		c, err := net.Dial("tcp", v.grpcAt)
		x.NoError(err)
		defer c.Close()

		// Taken by the server before the stop, which nothing on it can say: a
		// connection made after it is answered, and they are taken in turn.
		x.NoError(v.get(t.Context(), v.dial(t)))

		v.stop()
		v.ended(t, true)
		isCut(t, cut)
	})
}

// TestALoopThatDoesNotEndHoldsNoStop: the loops are told to stop at the moment
// the server is, and one that does not is waited for no longer than the server
// may take.
func TestALoopThatDoesNotEndHoldsNoStop(t *testing.T) {
	t.Parallel()
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	defer stop()
	never := make(chan struct{})
	defer close(never)

	ended := make(chan error, 1)
	go func() {
		ended <- cmd.Beside(ctx,
			func(context.Context) error { <-never; return nil },
			func(ctx context.Context) error { <-ctx.Done(); return nil },
		)
	}()
	stop()

	select {
	case err := <-ended:
		x.NoError(err)
	case <-time.After(cmd.ShutdownLimit + stopSlack):
		x.FailNow("the stop waits on a loop that does not end")
	}
	x.Equal(1, said.about(saidLoop), "it was left, and the log does not say so")
}

// TestALoopThatEndsIsWaitedFor: what a loop does once it is told is done before
// the process goes on to close what it does it with.
func TestALoopThatEndsIsWaitedFor(t *testing.T) {
	x := require.New(t)

	said := &stopLog{}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(said)))
	stop()

	given := false
	x.NoError(cmd.Beside(ctx,
		func(ctx context.Context) error {
			<-ctx.Done()
			time.Sleep(100 * time.Millisecond)
			given = true
			return nil
		},
		func(ctx context.Context) error { <-ctx.Done(); return nil },
	))
	x.True(given, "the loop was left in the middle of giving its lease back")
	x.Zero(said.about(saidLoop), "it ended, and the log says it did not")
}

// TestTheServerAndItsLoopsStopEachOther: whichever ends first, and with its
// error.
func TestTheServerAndItsLoopsStopEachOther(t *testing.T) {
	fell := errors.New("fell over")
	falls := func(context.Context) error { return fell }
	runs := func(ctx context.Context) error { <-ctx.Done(); return nil }

	require.ErrorIs(t, cmd.Beside(t.Context(), falls, runs), fell)
	require.ErrorIs(t, cmd.Beside(t.Context(), runs, falls), fell)
}
