package cmd_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"uuid"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/stretchr/testify/require"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/cmd"
	"github.com/lesomnus/levyan/internal/keyring"
	"github.com/lesomnus/levyan/internal/levyantest"
	"github.com/lesomnus/levyan/internal/pg"
)

func keyFile(t *testing.T, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "billing.key")
	require.NoError(t, os.WriteFile(p, []byte(rand.Text() + rand.Text())[:keyring.Size], 0o600))
	require.NoError(t, os.Chmod(p, mode))
	return p
}

// The keys billing keys are sealed under are opened where a process comes
// up, and what cannot be opened refuses it there, before the database is
// touched: a kind that is not built, or a key file that is not its owner's.
func TestBillingKeysAreOpenedWhereTheProcessComesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		c    keyring.Config
		says string
	}{
		"kms": {
			keyring.Config{Kind: keyring.KindKMS, Keys: []keyring.KeyConfig{{ID: "k1", File: keyFile(t, 0o400)}}, Seal: "k1"},
			"billing_keys.kind: kms is named and not built yet",
		},
		"a key others may read": {
			keyring.Config{Kind: keyring.KindFile, Keys: []keyring.KeyConfig{{ID: "k1", File: keyFile(t, 0o644)}}, Seal: "k1"},
			"billing_keys.keys[0].file: ",
		},
	} {
		// No database is named: it is not reached.
		_, err := cmd.Build(t.Context(), cmd.Config{BillingKeys: tc.c})
		require.ErrorContains(t, err, tc.says, name)
	}

	w := levyantest.New(t)
	require.Nil(t, w.S.BillingKeys, "a deployment that names none has none")
	_, err := pg.NewBillingKey("a-billing-key").Seal(w.S.BillingKeys, "a-row")
	require.Error(t, err, "and seals nothing")

	w = levyantest.New(t, func(c *cmd.Config) {
		c.BillingKeys = keyring.Config{Kind: keyring.KindFile, Keys: []keyring.KeyConfig{{ID: "2026-10", File: keyFile(t, 0o400)}}, Seal: "2026-10"}
	})
	require.Equal(t, "2026-10", w.S.BillingKeys.Current())
	sealed, err := pg.NewBillingKey("a-billing-key").Seal(w.S.BillingKeys, "a-row")
	require.NoError(t, err)
	k, err := pg.OpenBillingKey(w.S.BillingKeys, sealed, "a-row")
	require.NoError(t, err)
	require.Equal(t, "a-billing-key", k.Reveal())
}

// A key's verifier is answered by neither stack, though each row keeps it:
// the walled one by its gate, which stacks payday's Secret layer directly
// beneath itself, and the one with no wall by naming that layer, since it has
// no gate to stack it.
func TestAKeysVerifierIsAnsweredByNeitherStack(t *testing.T) {
	w := levyantest.New(t)
	ctx := t.Context()

	p := w.Product("loft")
	_, k := w.Key(p, "backend", nil)
	w.X.Empty(k.GetSecret(), "as it is issued")

	stored, err := w.S.Ent.ServiceKey.Get(ctx, uuid.UUID(k.GetId()))
	w.X.NoError(err)
	w.X.NotEmpty(stored.Secret, "the row keeps it")

	// The key itself, seeing its product.
	id, err := pdid.From(k.GetId())
	w.X.NoError(err)
	tenant, err := pdid.From(p.GetId())
	w.X.NoError(err)
	as := frame.Into(ctx, frame.New(id, tenant, frame.Whole()).WithScope(frame.Only(tenant)))

	for name, s := range map[string]levyan.Server{"Walled": w.S.Walled, "Ungated": w.S.Ungated} {
		v, err := s.ServiceKey().Get(as, levyan.ServiceKeyGetById(k.GetId()))
		w.X.NoError(err, name)
		w.X.Equal(k.GetId(), v.GetId(), name)
		w.X.Empty(v.GetSecret(), name)
	}
}
