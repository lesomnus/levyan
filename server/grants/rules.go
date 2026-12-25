package grants

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"uuid"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/payday/entitle"
	"github.com/lesomnus/payday/pdid"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/internal/ent"
	entgrant "github.com/lesomnus/levyan/internal/ent/grant"
	enttenant "github.com/lesomnus/levyan/internal/ent/tenant"
	"github.com/lesomnus/levyan/server/ledger"
)

// Rule is a source of grants by what levyan knows of a workspace's billing:
// a workspace with no payer past its grace is restricted (#4), and so is one
// whose payment is overdue (#11). It is the hook those plug into; a pass of
// [RenewLoop] asks each rule what it wants of each product, gives what it
// wants and does not have, and ends what it has and no longer wants.
//
// A rule's grants are its own, by its name: two rules may give one key of one
// workspace -- each its own grant, both in force -- and what one stops wanting
// is ended without the other's being touched. So two rules that give one key
// give it the same value, or the one whose grant began last decides; a
// restriction is ON from whichever rule restricts.
//
// What a rule gives is positive, as every grant is: a restriction is a grant
// that restricts when it is there (see the package). A rule that cannot say
// what it wants -- its reads failed -- answers an error, and nothing of its
// grants is ended for it: not knowing is not wanting nothing.
type Rule interface {
	// Name is what its grants say they come from: `payers.grace`. From
	// launch it never changes, since a grant of another name is another
	// rule's (CLAUDE.md, "Until launch").
	Name() string

	// Want is every grant the rule wants `product`'s workspaces to have at
	// `now`, read from `db`, the deployment's client -- of `product`'s rows
	// and of no other product's.
	Want(ctx context.Context, db *ent.Client, product uuid.UUID, now time.Time) ([]Want, error)
}

// Want is a grant a rule wants a workspace to have: given if it has none of
// the rule's, given again if the one it has gives another value, and kept,
// renewed, for as long as the rule goes on wanting it.
type Want struct {
	// Workspace is the workspace's row.
	Workspace uuid.UUID

	Key   string
	Value entitle.Value

	// From is when it is wanted from, after now: zero is now. A rule that
	// gives way to a grant given by hand (`plans`) wants its own where that
	// one ends, so that it is given ahead and the key is never without one.
	From time.Time

	// Desc is why, in a sentence, as the grant says it when it is given.
	Desc string
}

// Touched is a rule that is followed at once for the workspaces something it
// goes by was written of ([Grants.Touch]) -- a plan changed or assigned, a
// workspace arrived, a grant given by hand or ended -- as well as each pass
// of the loop, which is what is left for whatever that missed.
type Touched interface {
	Rule

	// Of is the rule asked of workspaces `ws` alone.
	Of(ws ...uuid.UUID) Rule
}

// Restricted is the key a product's workspace is restricted by, whichever
// rule restricts it -- a workspace nobody pays for (`payers.grace`), an
// invoice unpaid past its grace (`dunning`) -- so that the product checks one
// flag: its alias, as a key's first word is written, and `.restricted`,
// `loft.restricted`. Each rule's grant of it is its own, and the workspace is
// restricted while any is in force.
//
// It is the first of a restriction's two stages (#11, the owner's,
// 2026-11-01): the product stops what would grow what the workspace is billed
// for, and its everyday work goes on. The second is [Readonly].
func Restricted(alias string) (string, error) {
	return keyOf(alias, "restricted", "restrict its workspaces by")
}

// Readonly is the key a product's workspace is made read-only by, the second
// stage of a restriction, whichever rule makes it so -- a workspace nobody
// has paid for long enough (`payers.readonly`), an invoice unpaid long
// enough (`dunning.readonly`): its alias and `.readonly`, `loft.readonly`.
// The product refuses every write of a workspace given it but reading,
// exporting and downloading, paying, and closing or leaving it
// (docs/apps.md). Each rule's grant of it is its own, as of [Restricted],
// and a rule gives it no sooner than the workspace is restricted.
func Readonly(alias string) (string, error) {
	return keyOf(alias, "readonly", "make its workspaces read-only by")
}

// keyOf is `alias`'s key `word`, as a key's first word is written.
func keyOf(alias, word, what string) (string, error) {
	key := strings.ReplaceAll(alias, "-", "_") + "." + word
	if err := entitle.CheckKey(key); err != nil {
		return "", fmt.Errorf("grants: a product called %q has no key to %s: %w", alias, what, err)
	}

	return key, nil
}

// Follow is what `rules` want of every product, given, and what each gave
// and no longer wants, ended: of every rule of [Grants.Rules] when it names
// none. A rule followed outside the loop -- by a loop of its own, sooner than
// the grants' -- is the same rule, by its name, as the one in the loop's
// list, and following it twice is following it once.
func (g Grants) Follow(ctx context.Context, rules ...Rule) error {
	if len(rules) == 0 {
		rules = g.Rules
	}
	if len(rules) == 0 {
		return nil
	}

	ps, err := g.db().Tenant.Query().Order(ent.Asc(enttenant.FieldId)).Ids(ctx)
	if err != nil {
		return err
	}

	var errs []error
	for _, p := range ps {
		for _, r := range rules {
			if err := g.follow(ctx, p, r); err != nil {
				errs = append(errs, fmt.Errorf("%s of product %s: %w", r.Name(), pdid.Id(p), err))
			}
		}
	}

	return errors.Join(errs...)
}

// Touch follows, now, each rule that is [Touched] for workspaces `ws` of
// `product` alone -- for every one of the product's when it names none -- as
// whoever `ctx` is framed as.
func (g Grants) Touch(ctx context.Context, product uuid.UUID, ws ...uuid.UUID) error {
	var errs []error
	for _, r := range g.Rules {
		if t, ok := r.(Touched); ok {
			if err := g.follow(ctx, product, r, ws...); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", t.Name(), err))
			}
		}
	}

	return errors.Join(errs...)
}

// touched is [Grants.Touch] after a write that stands whatever comes of it:
// what fails is said in the log, and is the loop's to do.
func (g Grants) touched(ctx context.Context, product, ws uuid.UUID) {
	if err := g.Touch(ctx, product, ws); err != nil {
		log.From(ctx).WarnContext(ctx, "grants: following the rules a grant given by hand touches; the loop follows them at its next pass",
			slog.String("product", pdid.Id(product).String()), slog.String("workspace", pdid.Id(ws).String()), slog.Any("err", err))
	}
}

// still is whether rule `r` wants what it was read to want, `w`, of workspace
// `ws` -- or nothing of `key`, when `w` is nil -- asked again on the
// transaction that holds the workspace's row. A [Touched] rule is followed by
// more than the loop, so what one of two that follow it read may be old by
// the time it writes: it writes nothing then, and the other what is wanted.
// Any other rule is taken at its word.
func still(ctx context.Context, db *ent.Client, product uuid.UUID, r Rule, now time.Time, ws uuid.UUID, key string, w *Want) (bool, error) {
	t, ok := r.(Touched)
	if !ok {
		return true, nil
	}
	vs, err := t.Of(ws).Want(ctx, db, product, now)
	if err != nil {
		return false, err
	}
	for _, v := range vs {
		if v.Workspace == ws && v.Key == key {
			return w != nil && v.Value == w.Value && v.From.Equal(w.From), nil
		}
	}

	return w == nil, nil
}

// follow is one rule's grants of one product made what it wants: of
// workspaces `only` when it names any, which only a [Touched] rule may be.
func (g Grants) follow(ctx context.Context, product uuid.UUID, r Rule, only ...uuid.UUID) error {
	now := g.now()
	asked := r
	if t, ok := r.(Touched); ok && len(only) > 0 {
		asked = t.Of(only...)
	}
	wants, err := asked.Want(ctx, g.db(), product, now)
	if err != nil {
		return err
	}

	type of struct {
		ws  uuid.UUID
		key string
	}
	wanted := map[of]bool{}
	var errs []error
	for _, w := range wants {
		k := of{w.Workspace, w.Key}
		if wanted[k] {
			// A rule says what it wants of a key once; a second value of one
			// would end the first every pass.
			continue
		}
		wanted[k] = true

		_, err := g.give(ctx, Give{
			Product: pdid.Id(product),
			Key:     w.Key,
			Value:   w.Value,
			Source:  levyan.GrantSource_GRANT_SOURCE_RULE,
			Rule:    r.Name(),
			From:    w.From,
			Desc:    w.Desc,
			still: func(ctx context.Context, db *ent.Client) (bool, error) {
				return still(ctx, db, product, r, now, w.Workspace, w.Key, &w)
			},
		}, w.Workspace)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s of workspace %s: %w", w.Key, pdid.Id(w.Workspace), err))
		}
	}

	q := g.db().Grant.Query().
		Where(
			entgrant.TenantId(product),
			entgrant.Source(int32(levyan.GrantSource_GRANT_SOURCE_RULE)),
			entgrant.Rule(r.Name()),
			entgrant.DateErasedIsNil(),
			entgrant.Or(entgrant.Renews(true), entgrant.DateExpiredGT(now)),
		)
	if len(only) > 0 {
		q.Where(entgrant.WorkspaceIdIn(only...))
	}
	have, err := q.All(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, h := range have {
		if wanted[of{h.WorkspaceId, h.Key}] {
			continue
		}
		err := g.tx(ctx, func(s levyan.Server, db *ent.Client) error {
			if err := ledger.Lock(ctx, db, g.postgres(), h.WorkspaceId); err != nil {
				return err
			}
			if ok, err := still(ctx, db, product, r, now, h.WorkspaceId, h.Key, nil); err != nil || !ok {
				return err
			}
			_, err := g.end(ctx, s, db, h.Id, g.now())
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("ending grant %s: %w", pdid.Id(h.Id), err))
		}
	}

	return errors.Join(errs...)
}
