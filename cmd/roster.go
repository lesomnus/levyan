package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/roster/rstr"
	"github.com/lesomnus/roster/standing"
	"github.com/lesomnus/roster/tenancy"
)

// RosterMethods is every method levyan calls at roster, in either shape of
// key, and none it does not: whether an account is in good standing and
// roster's stream of who is not (of `standing.Methods`, the two levyan calls
// -- it draws nobody's picture and reads nobody's addresses), and what
// `tenancy` asks to name the directory (`tenancy.MethodsOf`) -- which one it
// is for a deployment key, and for a tenant key whose it is first.
//
// It is one list for both keys, since levyan is installed at roster before
// anybody says which it is given. deploy/roster/app.yaml, which it is
// installed from, and the documents that name a method are held to it
// (`TestWhatLevyanIsInstalledWithIsWhatItCalls`): a method added here is a
// release added there.
var RosterMethods = []string{
	rstr.HolderService_Get_FullMethodName,
	rstr.SyncService_Watch_FullMethodName,
	rstr.TenantService_Get_FullMethodName,
	rstr.MeService_Get_FullMethodName,
}

// Roster is the roster `c` names, as roster's `standing` asks it: dialed --
// lazily, so that a roster down is not a levyan that will not start -- with
// the key levyan holds there, and the directory its accounts are in. Nil, and
// nothing to close, when `c` names no roster.
//
// The connection and what a call goes out with are roster's `tenancy`. It
// serves one directory: a deployment key with none named, which `tenancy`
// reads as every tenant that nominated levyan, is refused.
func Roster(ctx context.Context, c RosterConfig) (*standing.Accounts, func() error, error) {
	if !c.Configured() {
		return nil, func() error { return nil }, nil
	}

	key, err := c.Key.Value()
	if err != nil {
		return nil, nil, fmt.Errorf("auth.roster.key: %w", err)
	}
	key = strings.TrimSpace(key)
	directory := strings.TrimPrefix(c.Directory, rstr.TenantMark)

	shape := "a tenant key, of its own directory"
	switch {
	case key == "":
		return nil, nil, errors.New("auth.roster.key: none, and roster answers nobody without one")
	case strings.HasPrefix(key, rstr.PrefixDeployment):
		if directory == "" {
			return nil, nil, errors.New("auth.roster.directory: a deployment key names the directory its accounts are in on every call, and this one names none")
		}
		shape = "a deployment key, in " + rstr.AtTenant(directory)
	case strings.HasPrefix(key, rstr.PrefixTenant):
		if directory != "" {
			return nil, nil, errors.New("auth.roster.directory: a tenant key is its own directory's, and names no other")
		}
	}

	d := tenancy.Dialing{Insecure: c.Insecure}
	if c.CaFile != "" {
		if d.Ca, err = os.ReadFile(c.CaFile); err != nil {
			return nil, nil, fmt.Errorf("auth.roster.ca_file: %w", err)
		}
	}
	conn, err := tenancy.Dial(c.Addr, d)
	if err != nil {
		return nil, nil, fmt.Errorf("auth.roster: addr %q, ca_file %q: %w", c.Addr, c.CaFile, err)
	}

	t, err := tenancy.New(tenancy.Config{Conn: conn, Key: key, Tenant: directory})
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("auth.roster.key: %w", err)
	}
	accounts, err := standing.New(standing.Config{Conn: conn, As: asItsOne(t, shape)})
	if err != nil {
		conn.Close()
		return nil, nil, err
	}

	log.From(ctx).InfoContext(ctx, "roster", "addr", c.Addr, "key", shape)

	return accounts, conn.Close, nil
}

// asItsOne is levyan at roster in the one directory `t` serves. Which that is
// roster says, at the first call and not before ([Roster] asks it nothing):
// until it has, a call is one roster could not be asked for, and what is
// logged of it says as whom, by `shape`, since roster refuses a directory it
// does not have in the words it refuses a key.
func asItsOne(t *tenancy.Tenancy, shape string) func(ctx context.Context) (context.Context, error) {
	return func(ctx context.Context) (context.Context, error) {
		served, err := t.Serves(ctx)
		if err != nil {
			return nil, fmt.Errorf("auth.roster: as %s: %w", shape, err)
		}
		if len(served) != 1 {
			return nil, fmt.Errorf("auth.roster: as %s: %d directories are served, and the accounts are in one: %w", shape, len(served), tenancy.ErrNotServed)
		}

		return t.Roster(ctx, served[0].Id)
	}
}
