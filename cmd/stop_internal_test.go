package cmd

import (
	"context"
	"testing"
	"time"

	"github.com/lesomnus/payday/pdtest"
	"github.com/stretchr/testify/require"
)

// TestWhatIsNotGivenBackHoldsNoStop: what the server was built on is given
// back as the process goes, for [CloseGrace] at most -- a roster, or a
// database, that says nothing back holds no exit.
func TestWhatIsNotGivenBackHoldsNoStop(t *testing.T) {
	x := require.New(t)

	c := Config{}
	c.Db.Driver, c.Db.Dsn = pdtest.DB(t)
	c.Watch.Broker = "memory"
	s, err := Build(t.Context(), c)
	x.NoError(err)
	never := make(chan struct{})
	defer close(never)
	s.closeRoster = func() error { <-never; return nil }

	ctx, stop := context.WithCancel(t.Context())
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
}
