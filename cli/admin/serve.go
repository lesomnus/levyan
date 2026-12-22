package admincli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/lesomnus/levyan/cmd"
)

// serve answers operators on `l` with `h` until the context is done, and stops
// as [cmd.Server.Serve] does and within the same parts: no new request is
// taken, what is being answered has [cmd.ShutdownGrace], what is still open then
// is cut and has [cmd.CutGrace] to end, and the access record is written once
// more. It returns when all of that is over, within [cmd.ShutdownLimit] of being
// told; a stop asked for is answered nil.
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
		cmd.SayStopping(after)

		// One grace for everything there is to stop, counted from here.
		grace, cancel := context.WithTimeout(after, cmd.ShutdownGrace)
		defer cancel()
		if cmd.DrainHttp(grace, srv) {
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
		case <-time.After(cmd.CutGrace):
		}
		cmd.SayCut(after)
	}()

	err := srv.Serve(l)
	end()

	// `Serve` returns as `Shutdown` begins, and the process ends once this
	// does: what is being answered is waited for here, or it is not at all.
	<-stopped
	s.WriteLast(after)

	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}
