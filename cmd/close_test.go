package cmd_test

import (
	"testing"
	"time"

	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/watch"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/levyan/cmd"
)

// A server's Watch is built on a broker, and Close closed the pool and left
// the broker: on `watch.broker: postgres` a listener and a publisher with a
// connection each, outside the pool, until the process ended (payday's
// migrating guide, "A server's `Close` closes its `Watch`").
//
// Asserted on `memory`, which runs wherever this does and is closed by the
// same call: a subscription open when the server closes has ended. That the
// `postgres` broker then lets go of its connections is payday's own test.
func TestClosingAServerClosesItsBroker(t *testing.T) {
	x := require.New(t)

	c := cmd.Config{}
	c.Db.Driver, c.Db.Dsn = pdtest.DB(t)
	c.Watch.Broker = "memory"
	s, err := cmd.Build(t.Context(), c)
	x.NoError(err)

	events, stop := s.Watch.Subscribe()
	defer stop()

	x.NoError(s.Close())

	ended := func(c <-chan watch.Event) bool {
		select {
		case _, ok := <-c:
			return !ok
		case <-time.After(5 * time.Second):
			return false
		}
	}
	x.True(ended(events), "a subscription outlived the server")

	// Twice is nothing.
	_ = s.Close()
}
