package admincli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/xli/cfg"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/pdid"
	pdserve "github.com/lesomnus/payday/serve"
	"github.com/lesomnus/payday/spin"

	"github.com/lesomnus/levyan/cmd"
	enttenant "github.com/lesomnus/levyan/internal/ent/tenant"
	"github.com/lesomnus/levyan/internal/levyantest"
	"github.com/lesomnus/levyan/server/admin"
	"github.com/lesomnus/levyan/server/pd"
)

// What a stop is at the operator's door: what [serve] does once its context is
// done, as `cmd`'s tests ask it of [cmd.Server.Serve].

const operatorKey = "alice-has-a-key-of-thirty-two-characters-or-more"

// lines is what the door logged, by message, dropping what it is handed with a
// context that is done, as an exporter that sends each record as it is made
// does.
type lines struct {
	mu sync.Mutex
	vs []string

	// What the line that a stop began waits for, where it is not nil.
	collector func()
}

func (h *lines) Enabled(context.Context, slog.Level) bool { return true }
func (h *lines) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *lines) WithGroup(string) slog.Handler            { return h }
func (h *lines) Handle(ctx context.Context, r slog.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	h.vs = append(h.vs, r.Message)
	wait := h.collector
	h.mu.Unlock()
	if wait != nil && strings.HasPrefix(r.Message, "stopping: what is being answered") {
		wait()
	}
	return nil
}

func (h *lines) about(what string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, v := range h.vs {
		if strings.HasPrefix(v, what) {
			n++
		}
	}
	return n
}

type stopping struct {
	*levyantest.World
	at     string
	stop   func()
	served chan error
	said   *lines
}

// serveToStop serves `h` -- the operator's routes where it is nil -- until its
// `stop` is called.
func serveToStop(t *testing.T, h http.Handler) *stopping {
	t.Helper()
	w := levyantest.New(t)

	if h == nil {
		ops, err := admin.Operators(map[string]cfg.Secret{"alice": levyantest.Secret(operatorKey)})
		w.X.NoError(err)
		routes := &admin.Routes{S: w.S, Operators: ops}
		w.X.NoError(routes.Sync(t.Context()))
		h = routes.Handler()
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	w.X.NoError(err)
	v := &stopping{World: w, at: l.Addr().String(), served: make(chan error, 1), said: &lines{}}
	ctx, stop := context.WithCancel(log.Into(context.Background(), slog.New(v.said)))
	t.Cleanup(stop)
	v.stop = stop
	go func() { v.served <- serve(ctx, w.S, h, l) }()

	return v
}

// ended waits for the door as long as levyan says a stop takes, and a busy
// machine's beside it.
func (v *stopping) ended(t *testing.T, cut bool) {
	t.Helper()

	select {
	case err := <-v.served:
		require.NoError(t, err, "a stop that was asked for is not a failure")
	case <-time.After(cmd.Stop.Limit() + 2*time.Second):
		require.FailNow(t, "the door was told to stop, and takes longer than it says it does")
	}
	require.Equal(t, 1, v.said.about("stopping: what is being answered"), "the log does not say once that a stop began")
	want := 0
	if cut {
		want = 1
	}
	require.Equal(t, want, v.said.about("stopping: the grace ran out"), "whether something was cut is not what the log says")
}

// putUp is an operator putting a product up, with its body kept back: it is
// being answered once the door asks for the body, which it does as it reads it.
func (v *stopping) putUp(t *testing.T, alias string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	x := require.New(t)

	body := fmt.Sprintf(`{"alias":%q,"name":%q}`, alias, alias)
	c, err := net.Dial("tcp", v.at)
	x.NoError(err)
	t.Cleanup(func() { c.Close() })
	_, err = fmt.Fprintf(c, "POST /admin/products HTTP/1.1\r\nHost: levyan\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", operatorKey, len(body))
	x.NoError(err)
	x.NoError(c.SetReadDeadline(time.Now().Add(cmd.Stop.Limit())))
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	x.NoError(err)
	x.Contains(line, "100 Continue", "the door is not answering it, so this proves nothing")
	_, err = r.ReadString('\n')
	x.NoError(err)

	return c, r, body
}

func (v *stopping) refuses(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		c, err := net.Dial("tcp", v.at)
		if err != nil {
			return true
		}
		c.Close()
		return false
	}, pdserve.ShutdownGrace/2, 5*time.Millisecond, "the door goes on taking connections")
}

// TestWhatAnOperatorAskedForIsDoneWhenTheDoorStops: what the door was
// answering when the stop began is answered, and written, while it takes
// nothing new -- and it has not returned before that, which is when the
// process would have ended.
func TestWhatAnOperatorAskedForIsDoneWhenTheDoorStops(t *testing.T) {
	x := require.New(t)
	v := serveToStop(t, nil)

	// A connection open from before, on which nothing is being answered.
	kept := &http.Client{Transport: &http.Transport{}}
	ask := func() (*http.Response, error) {
		req, err := http.NewRequest(http.MethodGet, "http://"+v.at+"/admin/products", nil)
		x.NoError(err)
		req.Header.Set("Authorization", "Bearer "+operatorKey)
		return kept.Do(req)
	}
	res, err := ask()
	x.NoError(err)
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	x.Equal(http.StatusOK, res.StatusCode)

	c, r, body := v.putUp(t, "loft")
	v.stop()
	v.refuses(t)
	_, err = ask()
	x.Error(err, "a connection that was open made a new request")
	select {
	case <-v.served:
		x.FailNow("the door returned over a request it was answering")
	default:
	}

	_, err = io.WriteString(c, body)
	x.NoError(err)
	res, err = http.ReadResponse(r, nil)
	x.NoError(err, "the request was cut")
	defer res.Body.Close()
	var p admin.Product
	x.NoError(json.NewDecoder(res.Body).Decode(&p), "answered %d", res.StatusCode)
	x.Equal(http.StatusOK, res.StatusCode)
	x.Equal("loft", p.Alias)
	v.ended(t, false)

	n, err := v.S.Ent.Tenant.Query().Where(enttenant.Alias("loft")).Count(t.Context())
	x.NoError(err)
	x.Equal(1, n)
}

// TestALineThatWaitsTakesNothingFromWhatIsBeingAnswered: as `cmd`'s test of the
// same name asks of [cmd.Server.Serve]. The line that says a stop began waits
// for longer than the whole grace, and what the door is answering has its grace
// all the same. It is finished a moment after the line has returned and not at
// once: a grace that the line had used up would have cut it by then.
func TestALineThatWaitsTakesNothingFromWhatIsBeingAnswered(t *testing.T) {
	x := require.New(t)
	v := serveToStop(t, nil)
	t.Parallel()

	returned := make(chan struct{})
	v.said.mu.Lock()
	v.said.collector = func() {
		defer close(returned)
		time.Sleep(pdserve.ShutdownGrace + 200*time.Millisecond)
	}
	v.said.mu.Unlock()

	c, r, body := v.putUp(t, "loft")
	v.stop()
	<-returned
	time.Sleep(500 * time.Millisecond)

	_, err := io.WriteString(c, body)
	x.NoError(err)
	x.NoError(c.SetReadDeadline(time.Now().Add(pdserve.ShutdownGrace)))
	res, err := http.ReadResponse(r, nil)
	x.NoError(err, "the request was cut")
	defer res.Body.Close()
	said, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusOK, res.StatusCode, "%s", said)
	v.ended(t, false)
}

// TestWhatTheDoorAnswersWhileItStopsIsOnTheAccessRecord: what a request puts on
// the record after the stop began is there once the door has stopped, though
// the record's own loop, which runs beside it, wrote for the last time as the
// stop began. One that ended within the grace, and one the end of it cut.
//
// The request is the test's own: no route of the door's puts a read there yet.
func TestWhatTheDoorAnswersWhileItStopsIsOnTheAccessRecord(t *testing.T) {
	for _, cut := range []bool{false, true} {
		t.Run(fmt.Sprintf("cut=%v", cut), func(t *testing.T) {
			x := require.New(t)
			var v *stopping
			held, leave := make(chan struct{}), make(chan struct{})
			v = serveToStop(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(held)
				select {
				case <-leave:
				case <-r.Context().Done():
					// It is a moment before what was cut has said so.
					time.Sleep(pdserve.CutGrace / 4)
				}
				v.S.Access.Queue(access.Records(r.Context(), "/admin/held", access.Read, "ok", []access.Subject{{Id: pdid.New(pd.BillingAccountDomain)}}, nil, time.Now())...)
			}))

			lctx, end := context.WithCancel(context.Background())
			defer end()
			loop := make(chan error, 1)
			go func() { loop <- spin.Run(lctx, func(yield func(any) bool) { yield(v.S.Access) }) }()

			answered := make(chan error, 1)
			go func() {
				res, err := http.Get("http://" + v.at)
				if err == nil {
					res.Body.Close()
				}
				answered <- err
			}()
			<-held
			v.stop()
			end()
			x.NoError(<-loop)
			if !cut {
				close(leave)
				x.NoError(<-answered)
			}
			v.ended(t, cut)

			n, err := v.S.Ent.Access.Query().Count(t.Context())
			x.NoError(err)
			x.Equal(1, n, "it was answered, and is not on the record")
		})
	}
}

// TestTheDoorStopsWhateverIsOpen: with a request whose body never comes, and
// with one that does not look at its context and a store that does not answer,
// which is the longest there is.
func TestTheDoorStopsWhateverIsOpen(t *testing.T) {
	t.Run("a request that never ends", func(t *testing.T) {
		v := serveToStop(t, nil)
		t.Parallel()

		c, r, _ := v.putUp(t, "loft")
		v.stop()
		v.ended(t, true)

		require.NoError(t, c.SetReadDeadline(time.Now().Add(pdserve.ShutdownGrace)))
		_, err := io.Copy(io.Discard, r)
		var late net.Error
		require.False(t, errors.As(err, &late) && late.Timeout(), "the door returned and left the request open")
	})

	t.Run("one that does not look at its context, and a store that does not answer", func(t *testing.T) {
		held, never := make(chan struct{}), make(chan struct{})
		v := serveToStop(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(held)
			<-never
		}))
		t.Cleanup(func() { close(never) })
		v.S.Access.Sink = func(ctx context.Context, _ []access.Record) error {
			<-ctx.Done()
			return ctx.Err()
		}
		v.S.Access.Queue(access.Record{Id: pdid.New(pd.AccessDomain)})
		t.Parallel()

		go func() { _, _ = http.Get("http://" + v.at) }()
		<-held
		v.stop()
		v.ended(t, true)
		require.Equal(t, 1, v.said.about("access: the record waiting to be written was lost"))
	})
}
