package admincli

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/lesomnus/otx/log"
	pdserve "github.com/lesomnus/payday/serve"

	"github.com/lesomnus/levyan/cmd"
)

// serve answers operators on `l` with `h` until the context is done, and stops
// as [cmd.Server.Serve] does and within the same parts, payday's: no new request
// is taken, what is being answered has [pdserve.ShutdownGrace], what is still
// open then is cut and has [pdserve.CutGrace] to end, and the access record is
// written once more. It returns when all of that is over, within
// [pdserve.Stop.Limit] of being told; a stop asked for is answered nil.
//
// Its own, and not [pdserve.Stop.Serve], which stops the HTTP servers in front
// of a gRPC server and waits for what it cut by waiting for that one. Nothing is
// behind this door: what a request reads is on the access record as its handler
// ends, so the handlers are what is waited for.
func serve(ctx context.Context, s *cmd.Server, h http.Handler, l net.Listener) error {
	// Ended by the stop that was asked for, or below by a listener that failed.
	serving, end := context.WithCancel(ctx)
	defer end()
	after := context.WithoutCancel(ctx)

	// What a request is made under: not `ctx`, whose end is the stop, or the
	// stop would cancel what it waits for. The end of the grace ends it.
	base, cut := context.WithCancel(after)
	defer cut()

	// Held to read by each request that is being answered, so that taking it
	// waits for them all: once a server is closed, `net/http` does not say when
	// what it was answering has ended.
	var answering sync.RWMutex
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answering.RLock()
			defer answering.RUnlock()
			h.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return base },
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-serving.Done()

		// Said before the grace begins, and not inside it: a line that has to
		// wait on its collector, as each does with the telemetry's queue off,
		// takes nothing from what is being answered.
		sayStopping(after)

		// One grace for everything there is to stop, counted from here.
		grace, cancel := context.WithTimeout(after, pdserve.ShutdownGrace)
		defer cancel()
		if drainHttp(grace, srv) {
			return
		}

		cut()
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			answering.Lock()
			defer answering.Unlock()
		}()
		select {
		case <-ended:
		case <-time.After(pdserve.CutGrace):
		}
		sayCut(after)
	}()

	err := srv.Serve(l)
	end()

	// `Serve` returns as `Shutdown` begins, and the process ends once this
	// does: what is being answered is waited for here, or it is not at all.
	<-stopped
	writeLast(after, s)

	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// sayStopping is the log's line that a stop has begun, in the words `levyan
// serve` says it in.
func sayStopping(ctx context.Context) {
	log.From(ctx).InfoContext(ctx, "stopping: what is being answered is waited for", slog.Duration("grace", pdserve.ShutdownGrace))
}

// sayCut is its line that the grace ran out on something. With none, everything
// was answered.
func sayCut(ctx context.Context) {
	log.From(ctx).InfoContext(ctx, "stopping: the grace ran out, and what was still open was cut", slog.Duration("grace", pdserve.ShutdownGrace))
}

// writeLast writes what waits on the access record, for [pdserve.LastWrite] at
// most: the last thing the door does once it has stopped answering. `ctx` is one
// the stop did not end.
func writeLast(ctx context.Context, s *cmd.Server) {
	last, cancel := context.WithTimeout(ctx, pdserve.LastWrite)
	defer cancel()
	if err := s.Access.Flush(last); err != nil {
		log.From(ctx).ErrorContext(ctx, "access: the record waiting to be written was lost as the server stopped", "rows", s.Access.Pending(), "err", err)
	}
}

// drainHttp lets the requests `srv` is answering end, and cuts what is still
// open when `grace` is over. It answers whether there was nothing left to cut.
//
// Neither half is waited for past the grace: both close connections one after
// another, looking at no context as they do.
func drainHttp(grace context.Context, srv *http.Server) bool {
	done := make(chan error, 1)
	go func() { done <- srv.Shutdown(grace) }()

	select {
	case err := <-done:
		if err == nil {
			return true
		}
	case <-grace.Done():
	}

	go srv.Close()

	return false
}
