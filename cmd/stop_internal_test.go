package cmd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/serve"
	"github.com/stretchr/testify/require"
)

// TestWhatIsNotGivenBackHoldsNoStop: what the server was built on is given
// back as the process goes, for [serve.CloseGrace] at most -- a roster, or a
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
				Stop.Close(ctx, s.Close)
			}()
			select {
			case <-ended:
			// Beside the grace, a busy machine's.
			case <-time.After(serve.CloseGrace + 2*time.Second):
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
