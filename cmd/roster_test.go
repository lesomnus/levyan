package cmd_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/roster/embedded"
	"github.com/lesomnus/roster/rostertest"
	"github.com/lesomnus/roster/rstr"
	"github.com/lesomnus/roster/standing"
	"github.com/lesomnus/roster/tenancy"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/levyan/cmd"
	"github.com/lesomnus/levyan/internal/levyantest"
)

// levyan's connection to roster, against roster itself (`rostertest`):
// levyan installed in acme with what it asks and nothing else, and every
// connection made by [cmd.Roster], as `levyan serve` makes it.

// newRoster is a roster with levyan installed in acme.
func newRoster(t *testing.T, allow ...string) *rostertest.External {
	t.Helper()
	if len(allow) == 0 {
		allow = cmd.RosterMethods
	}

	return rostertest.NewExternal(t, rostertest.App("levyan"), rostertest.Allow(allow...))
}

// at is the configuration of a roster on a loopback port, in plaintext.
func at(addr, key, directory string) cmd.RosterConfig {
	return cmd.RosterConfig{Addr: addr, Key: levyantest.Secret(key), Directory: directory, Insecure: true}
}

// dial is [cmd.Roster], closed as the test ends.
func dial(t *testing.T, ctx context.Context, c cmd.RosterConfig) *standing.Accounts {
	t.Helper()
	a, stop, err := cmd.Roster(ctx, c)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stop() })

	return a
}

// logged is a context whose log is kept.
func logged(ctx context.Context) (context.Context, *kept) {
	k := &kept{}
	return log.Into(ctx, slog.New(slog.NewTextHandler(k, nil))), k
}

type kept struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (k *kept) Write(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.b.Write(p)
}

func (k *kept) String() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.b.String()
}

// What roster says of an account is what levyan holds it to, whichever key
// it was given: in good standing, suspended, let back, signed out everywhere,
// erased, and nobody -- never there, or of another tenant, which this key
// does not see.
func TestAnAccountsStandingIsWhatRosterSays(t *testing.T) {
	e := newRoster(t)
	elsewhere := e.Person(t, e.Beta, "lee")

	for name, tc := range map[string]struct{ key, directory string }{
		"a deployment key, and the directory's alias":      {e.Key, "acme"},
		"a deployment key, and its alias as roster's":      {e.Key, "@acme"},
		"a deployment key, and the directory's identifier": {e.Key, e.Acme.String()},
		"the directory's own key":                          {e.TenantKey, ""},
		"a key read with the line it was kept on":          {e.Key + "\n", "acme"},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			ctx := t.Context()
			a := dial(t, ctx, at(e.Addr, tc.key, tc.directory))
			who := e.Person(t, e.Acme, "p-"+levyantest.Account().String())
			began := time.Now()
			// Asked of roster, and not of what was kept.
			held := func(who pdid.Id) error {
				a.Recheck(who)
				return a.Held(ctx, who, began)
			}

			x.NoError(held(who))
			st, err := a.StandingOf(ctx, who)
			x.NoError(err)
			x.Equal(e.Acme, st.Tenant)

			e.Suspend(t, who)
			x.ErrorIs(held(who), standing.ErrRefused)
			e.Reinstate(t, who)
			x.NoError(held(who))
			e.SignOutEverywhere(t, who)
			x.ErrorIs(held(who), standing.ErrRefused)
			x.NoError(a.Held(ctx, who, time.Now().Add(time.Minute)), "what began since is good")

			e.Erase(t, who)
			err = held(who)
			x.ErrorIs(err, standing.ErrRefused)
			x.ErrorIs(err, standing.ErrNoPerson)
			for _, v := range []pdid.Id{levyantest.Account(), elsewhere} {
				x.ErrorIs(held(v), standing.ErrNoPerson)
			}
		})
	}
}

// What an operator does at roster is heard on the stream, with either key,
// and drops what levyan knew of the account.
func TestWhatRosterSaysIsHeard(t *testing.T) {
	e := newRoster(t)

	for name, tc := range map[string]struct{ key, directory string }{
		"a deployment key":        {e.Key, "acme"},
		"the directory's own key": {e.TenantKey, ""},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			ctx, stop := context.WithCancel(t.Context())
			ctx, said := logged(ctx)
			a := dial(t, ctx, at(e.Addr, tc.key, tc.directory))
			who := e.Person(t, e.Acme, "p-"+levyantest.Account().String())

			heard := make(chan standing.Standing, 8)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = a.Follow(ctx, func(_ context.Context, v standing.Standing) error {
					heard <- v
					return nil
				})
			}()
			defer func() { stop(); <-done }()
			x.Eventually(func() bool { return strings.Contains(said.String(), "listening to roster's sync stream") },
				10*time.Second, 10*time.Millisecond)

			x.NoError(a.Held(ctx, who, time.Now()))
			e.Suspend(t, who)
			select {
			case v := <-heard:
				x.Equal(who, v.Holder)
				x.False(v.Disabled.IsZero())
			case <-time.After(10 * time.Second):
				t.Fatal("not heard: " + said.String())
			}
			x.ErrorIs(a.Held(ctx, who, time.Now()), standing.ErrRefused, "what was known is dropped")
		})
	}
}

// A roster that is down is no reason for levyan not to start: nothing is
// asked of it as it is dialed. Until it can be asked no account is served,
// and none is said to be nobody; and it is asked again by itself.
func TestARosterThatIsDownIsAskedOnceItIsUp(t *testing.T) {
	e := newRoster(t)

	for name, tc := range map[string]struct{ key, directory string }{
		"a deployment key":        {e.Key, "acme"},
		"the directory's own key": {e.TenantKey, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := require.New(t)
			ctx := t.Context()
			g := through(t, e.Addr, nil)
			g.shut.Store(true)
			a := dial(t, ctx, at(g.addr, tc.key, tc.directory))
			x.Zero(g.came.Load(), "nothing is asked as levyan starts")

			err := a.Held(ctx, e.Kim, time.Now())
			x.ErrorIs(err, standing.ErrUnreachable)
			x.NotErrorIs(err, standing.ErrRefused)

			g.shut.Store(false)
			// `standing.HeldRetry` and `tenancy.UnknownRetry`, one after the
			// other at the worst, and gRPC's own wait to dial again.
			x.Eventually(func() bool { return a.Held(ctx, e.Kim, time.Now()) == nil },
				3*(standing.HeldRetry+tenancy.UnknownRetry), 50*time.Millisecond)
		})
	}
}

// The directory is the tenant it was when levyan first asked: renamed at
// roster, a levyan that is up goes on. One started after that with the old
// name cannot ask -- which is no word on any account -- and one told the
// tenant's identifier, or holding its own key, never knew the name.
func TestADirectoryRenamedAtRosterIsTheSameOne(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := newRoster(t)

	up := dial(t, ctx, at(e.Addr, e.Key, "acme"))
	x.NoError(up.Held(ctx, e.Kim, time.Now()))

	_, err := e.Server.Ungated.Tenant().Patch(ctx, rstr.TenantPatchRequest_builder{
		Ref: rstr.TenantRef_builder{Id: e.Acme.Bytes()}.Build(), Alias: proto.String("acme-2"),
		DateUpdatedForce: proto.Bool(true),
	}.Build())
	x.NoError(err)

	up.Recheck(e.Kim)
	x.NoError(up.Held(ctx, e.Kim, time.Now()), "up when it was renamed")
	x.NoError(dial(t, ctx, at(e.Addr, e.Key, "acme-2")).Held(ctx, e.Kim, time.Now()))
	x.NoError(dial(t, ctx, at(e.Addr, e.Key, e.Acme.String())).Held(ctx, e.Kim, time.Now()))
	x.NoError(dial(t, ctx, at(e.Addr, e.TenantKey, "")).Held(ctx, e.Kim, time.Now()))

	err = dial(t, ctx, at(e.Addr, e.Key, "acme")).Held(ctx, e.Kim, time.Now())
	x.ErrorIs(err, standing.ErrUnreachable)
	x.NotErrorIs(err, standing.ErrRefused)
	x.ErrorContains(err, "acme")
}

// roster's certificate is held to `ca_file`, and to the system's roots where
// that is not said.
func TestRosterIsReachedOverTLS(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	e := newRoster(t)

	// A certificate of 127.0.0.1's own, as the standard library's tests have
	// one, in front of the roster.
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	g := through(t, e.Addr, &tls.Config{Certificates: s.TLS.Certificates, NextProtos: []string{"h2"}})
	ca := filepath.Join(t.TempDir(), "ca.pem")
	x.NoError(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600))

	c := at(g.addr, e.Key, "acme")
	c.Insecure = false
	err := dial(t, ctx, c).Held(ctx, e.Kim, time.Now())
	x.ErrorIs(err, standing.ErrUnreachable)
	x.ErrorContains(err, "certificate")

	c.CaFile = ca
	x.NoError(dial(t, ctx, c).Held(ctx, e.Kim, time.Now()))
}

// A key, a directory or a CA that cannot be what levyan needs is refused as
// it starts, by the name of the setting that says it.
func TestARosterThatCouldNotBeAskedIsRefusedAtTheStart(t *testing.T) {
	dir := t.TempDir()
	none := filepath.Join(dir, "none.pem")
	require.NoError(t, os.WriteFile(none, []byte("no certificate\n"), 0o600))

	for name, tc := range map[string]struct {
		c    cmd.RosterConfig
		says []string
	}{
		"no key":                                  {at("roster:50051", "", "loft"), []string{"auth.roster.key: none"}},
		"a key of nothing but space":              {at("roster:50051", " \n", "loft"), []string{"auth.roster.key: none"}},
		"a key that is neither":                   {at("roster:50051", "lvk_x", "loft"), []string{"auth.roster.key: ", rstr.PrefixDeployment, rstr.PrefixTenant}},
		"a deployment key with no directory":      {at("roster:50051", "rk_x", ""), []string{"auth.roster.directory: a deployment key names the directory"}},
		"a deployment key whose directory is a @": {at("roster:50051", "rk_x", "@"), []string{"auth.roster.directory: a deployment key names the directory"}},
		"a tenant key with a directory":           {at("roster:50051", "rt_x", "loft"), []string{"auth.roster.directory: a tenant key is its own directory's"}},
		"a CA that is not there": {
			cmd.RosterConfig{Addr: "roster:50051", Key: levyantest.Secret("rt_x"), CaFile: filepath.Join(dir, "gone.pem")},
			[]string{"auth.roster.ca_file: ", "gone.pem"},
		},
		"a CA with no certificate in it": {
			cmd.RosterConfig{Addr: "roster:50051", Key: levyantest.Secret("rt_x"), CaFile: none},
			[]string{"ca_file", "none.pem", "no certificate"},
		},
		"a CA beside plaintext": {
			cmd.RosterConfig{Addr: "roster:50051", Key: levyantest.Secret("rt_x"), CaFile: none, Insecure: true},
			[]string{"ca_file", "plaintext"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := cmd.Roster(t.Context(), tc.c)
			for _, v := range tc.says {
				require.ErrorContains(t, err, v)
			}
		})
	}

	a, stop, err := cmd.Roster(t.Context(), cmd.RosterConfig{})
	require.NoError(t, err)
	require.Nil(t, a, "no roster named is none")
	require.NoError(t, stop())
}

// Every method levyan is installed with is one it cannot do without: a key
// that lists all but it leaves an account unasked about, or the stream
// refused, and what is said names the method. A deployment key does without
// one, `MeService/Get`, which is how a tenant key learns whose it is.
func TestLevyanAsksForNothingItDoesNotCall(t *testing.T) {
	e := newRoster(t)

	for i, m := range cmd.RosterMethods {
		t.Run(m, func(t *testing.T) {
			x := require.New(t)
			ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
			defer stop()
			ctx, said := logged(ctx)
			v, err := e.Server.Ungated.ApiKey().Issue(ctx, rstr.ApiKeyIssueRequest_builder{
				Holder: rstr.HolderRef_builder{Id: e.App.Bytes()}.Build(), Alias: "less-" + string(rune('a'+i)),
				Methods: slices.DeleteFunc(slices.Clone(cmd.RosterMethods), func(v string) bool { return v == m }),
			}.Build())
			x.NoError(err)
			a := dial(t, ctx, at(e.Addr, v.GetToken(), ""))

			err = a.Held(ctx, e.Kim, time.Now())
			if m != rstr.SyncService_Watch_FullMethodName {
				x.ErrorIs(err, standing.ErrUnreachable)
				x.ErrorContains(err, m)
				return
			}

			x.NoError(err)
			done := make(chan struct{})
			go func() { defer close(done); _ = a.Follow(ctx, nil) }()
			x.Eventually(func() bool { return strings.Contains(said.String(), "refuses this app its sync stream") },
				10*time.Second, 10*time.Millisecond)
			stop()
			<-done
		})
	}

	less := newRoster(t, slices.DeleteFunc(slices.Clone(cmd.RosterMethods), func(v string) bool {
		return v == rstr.MeService_Get_FullMethodName
	})...)
	require.NoError(t, dial(t, t.Context(), at(less.Addr, less.Key, "acme")).Held(t.Context(), less.Kim, time.Now()))
}

// What an operator installs levyan with is what it calls: roster's own
// reader reads deploy/roster/app.yaml, whose releases allow [cmd.RosterMethods]
// between them and nothing else; the key README.md has made for a directory
// lists the same; and no document names a method of roster's levyan does not
// call.
func TestWhatLevyanIsInstalledWithIsWhatItCalls(t *testing.T) {
	x := require.New(t)

	for _, c := range []tenancy.Config{{Key: rstr.PrefixDeployment, Tenant: "loft"}, {Key: rstr.PrefixTenant}} {
		x.NotEmpty(tenancy.MethodsOf(c))
		x.Subset(cmd.RosterMethods, tenancy.MethodsOf(c))
	}

	d, err := embedded.ReadDocument("../deploy/roster/app.yaml")
	x.NoError(err)
	x.Equal("levyan", d.Name)
	var allow []string
	for _, r := range d.Releases {
		allow = append(allow, r.Allow...)
		x.Empty(r.Itself)
		x.Empty(r.Serves, "levyan serves roster's tenants nothing")
		x.Empty(r.Roles, "and ships no role")
	}
	x.ElementsMatch(cmd.RosterMethods, allow)

	readme, err := os.ReadFile("../README.md")
	x.NoError(err)
	x.Contains(string(readme), "--allow '"+strings.Join(cmd.RosterMethods, ",")+"'")

	method := regexp.MustCompile(`/roster\.\w+/[\w*]+`)
	docs, err := filepath.Glob("../docs/*.md")
	x.NoError(err)
	for _, p := range append(docs, "../README.md", "../CLAUDE.md", "../levyan.yaml", "../deploy/k8s/README.md", "../deploy/k8s/config.yaml", "../deploy/k8s/levyan.yaml") {
		b, err := os.ReadFile(p)
		x.NoError(err)
		for _, m := range method.FindAllString(string(b), -1) {
			x.Contains(cmd.RosterMethods, m, p)
		}
	}
}

// gate is a way to a roster that a test shuts: while it is, a connection is
// closed as it comes.
type gate struct {
	addr string
	shut atomic.Bool
	came atomic.Int64
}

// through is a gate in front of `to`, over TLS where `c` says so.
func through(t *testing.T, to string, c *tls.Config) *gate {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	if c != nil {
		l = tls.NewListener(l, c)
	}
	t.Cleanup(func() { l.Close() })

	g := &gate{addr: l.Addr().String()}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			g.came.Add(1)
			if g.shut.Load() {
				in.Close()
				continue
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("tcp", to)
				if err != nil {
					return
				}
				defer out.Close()
				go func() { defer out.Close(); _, _ = io.Copy(out, in) }()
				_, _ = io.Copy(in, out)
			}()
		}
	}()

	return g
}
