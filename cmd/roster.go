package cmd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/roster/standing"
)

// rosterAt is the header a deployment key's call names the directory it is
// about in, and how a directory is written there (roster's `front.HeaderAt`,
// `front.TenantMark`).
const (
	rosterAt   = "roster-at"
	rosterMark = "@"
)

// rosterKeepalive is how levyan's connection to roster asks whether it is
// still there: a ping every thirty seconds of quiet, and ten seconds' wait.
var rosterKeepalive = keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}

// Roster is the roster `c` names, as roster's `standing` asks it: dialed --
// lazily, so that a roster down is not a levyan that will not start -- with
// the key levyan holds there, and the directory its accounts are in. Nil, and
// nothing to close, when `c` names no roster.
func Roster(ctx context.Context, c RosterConfig) (*standing.Accounts, func() error, error) {
	if !c.Configured() {
		return nil, func() error { return nil }, nil
	}

	key, err := c.Key.Value()
	if err != nil {
		return nil, nil, fmt.Errorf("auth.roster.key: %w", err)
	}
	key = strings.TrimSpace(key)

	var as func(ctx context.Context) (context.Context, error)
	switch {
	case strings.HasPrefix(key, "rk_"):
		if c.Directory == "" {
			return nil, nil, errors.New("auth.roster.directory: a deployment key names the directory its accounts are in on every call, and this one names none")
		}
		at := rosterMark + strings.TrimPrefix(c.Directory, rosterMark)
		as = func(ctx context.Context) (context.Context, error) {
			return metadata.AppendToOutgoingContext(auth.BearerProvider(key).Provide(ctx), rosterAt, at), nil
		}
	case strings.HasPrefix(key, "rt_"):
		if c.Directory != "" {
			return nil, nil, errors.New("auth.roster.directory: a tenant key is its own directory's, and names no other")
		}
		as = func(ctx context.Context) (context.Context, error) {
			return auth.BearerProvider(key).Provide(ctx), nil
		}
	default:
		return nil, nil, errors.New("auth.roster.key: neither rk_ nor rt_, which is how roster says what a key is")
	}

	var creds credentials.TransportCredentials
	switch {
	case c.Insecure:
		creds = insecure.NewCredentials()
	case c.CaFile != "":
		pem, err := os.ReadFile(c.CaFile)
		if err != nil {
			return nil, nil, fmt.Errorf("auth.roster.ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, nil, fmt.Errorf("auth.roster.ca_file: %s holds no certificate", c.CaFile)
		}
		creds = credentials.NewTLS(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	default:
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}

	// The connection holds roster's sync stream (`levyan.roster-stream`), on
	// which roster sends nothing while nothing happens: without a ping a path
	// that goes dark is not noticed, and the follower hears nothing more with
	// nothing to say so. With one it is noticed within forty seconds, the
	// stream is opened again, and the follower says both in the log. The
	// numbers are what roster tells a follower to dial with (roster's
	// `docs/relying-app.md` and `docs/operating.md`, "A stream held open"):
	// above its `server.keepalive.min_time`, twenty seconds by default, or
	// roster hangs up on the client.
	conn, err := grpc.NewClient(c.Addr, grpc.WithTransportCredentials(creds), grpc.WithKeepaliveParams(rosterKeepalive))
	if err != nil {
		return nil, nil, fmt.Errorf("auth.roster.addr: %w", err)
	}
	accounts, err := standing.New(standing.Config{Conn: conn, As: as})
	if err != nil {
		conn.Close()
		return nil, nil, err
	}

	shape := "a tenant key, of its own directory"
	if strings.HasPrefix(key, "rk_") {
		shape = "a deployment key, in @" + strings.TrimPrefix(c.Directory, rosterMark)
	}
	log.From(ctx).InfoContext(ctx, "roster", "addr", c.Addr, "key", shape)

	return accounts, conn.Close, nil
}
