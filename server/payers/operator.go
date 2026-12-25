package payers

import (
	"context"
	"time"
	"uuid"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/internal/ent"
	entbillingaccount "github.com/lesomnus/levyan/internal/ent/billingaccount"
	entdeparture "github.com/lesomnus/levyan/internal/ent/departure"
	"github.com/lesomnus/levyan/server/billing"
	"github.com/lesomnus/levyan/server/ledger"
)

// Set is an operator saying that workspace `key` of `product` is paid for
// with billing account `account`, by whoever it is of: for a workspace
// whose people cannot say so themselves -- one that arrived with no creator,
// or paid for under a contract an operator opened the billing account for.
// Only an operator's own frame sets one.
//
// A period has one payer at most, here as everywhere. While nobody has paid
// for any of the period now open, it pays from the start of it, or from when
// the workspace began if that is later -- never of a period before it, whose
// statement may be on its way: what was used then is billed to nobody. Once
// somebody has, it pays from the end of the period, and whoever would have
// paid from then pays no longer. What was offered of the workspace is
// withdrawn, and the billing account it is already paid for with changes
// nothing.
func (p Payers) Set(ctx context.Context, product, key, account pdid.Id) (State, error) {
	if !Operator(ctx) {
		return State{}, status.Error(codes.PermissionDenied, "who pays for a workspace is set by an operator; an account says so itself, by an offer")
	}
	ws, ok, err := Workspace(ctx, p.db(), product.Uuid(), key)
	if err != nil {
		return State{}, err
	}
	if !ok {
		return State{}, notArrived(key)
	}

	var out State
	err = p.held(ctx, ws, func(s levyan.Server, db *ent.Client) error {
		if err := gone(ctx, db, product.Uuid(), ws, key); err != nil {
			return err
		}
		ba, err := payable(ctx, db, account)
		if err != nil {
			return err
		}

		ls, err := links(ctx, db, product.Uuid(), ws)
		if err != nil {
			return err
		}
		from, err := settable(ctx, db, product.Uuid(), ws, ls, p.now())
		if err != nil {
			return err
		}
		if l := at(ls, from); l == nil || l.DateEnd != nil || l.BillingAccountId != ba.Id {
			for _, l := range ls {
				if _, err := end(ctx, s, l, from, levyan.LinkEnded_LINK_ENDED_REPLACED); err != nil {
					return err
				}
			}
			if _, err := add(ctx, s, product.Uuid(), ws, pdid.Id(ba.Owner), ba.Id, from, levyan.LinkBegan_LINK_BEGAN_SET, uuid.UUID{}); err != nil {
				return err
			}
			if err := withdraw(ctx, s, db, product.Uuid(), ws, pdid.Nil, p.now()); err != nil {
				return err
			}
		}

		out, err = p.state(ctx, db, product.Uuid(), key, ws)
		return err
	})

	return out, err
}

// payable is billing account `id`, that a workspace may be paid for with: one
// not forgotten, of an account roster has not said is gone.
func payable(ctx context.Context, db *ent.Client, id pdid.Id) (*ent.BillingAccount, error) {
	v, err := db.BillingAccount.Query().
		Where(entbillingaccount.Id(id.Uuid()), entbillingaccount.DateForgottenIsNil()).
		Only(ctx)
	if ent.IsNotFound(err) {
		return nil, status.Errorf(codes.NotFound, "no billing account is %s", id)
	}
	if err != nil {
		return nil, err
	}

	gone, err := db.Departure.Query().Where(entdeparture.Account(v.Owner), entdeparture.DateBackIsNil()).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if gone {
		return nil, status.Errorf(codes.FailedPrecondition, "roster says the account billing account %s is of is suspended or gone, so it pays for nothing", id)
	}

	return v, nil
}

// settable is from when a payer set at `now` pays for workspace `ws`, whose
// links are `ls`: the start of the period open then, or when the workspace
// began, while nobody has paid for any of it, and its end otherwise.
func settable(ctx context.Context, db *ent.Client, product, ws uuid.UUID, ls []*ent.Link, now time.Time) (time.Time, error) {
	t, err := db.Tenant.Get(ctx, product)
	if err != nil {
		return time.Time{}, err
	}
	terms, err := billing.TermsOf(t)
	if err != nil {
		return time.Time{}, err
	}
	cur, err := billing.Current(ctx, db, product, terms, now)
	if err != nil {
		return time.Time{}, err
	}
	for _, l := range ls {
		if l.DateStart.Before(cur.End) && (l.DateEnd == nil || l.DateEnd.After(cur.Start)) {
			return cur.End, nil
		}
	}

	since, ok, err := billing.Rater{Db: db}.Since(ctx, product, ws)
	if err != nil {
		return time.Time{}, err
	}
	if from := ledger.Moment(since); ok && from.After(cur.Start) && from.Before(cur.End) {
		return from, nil
	}

	return cur.Start, nil
}
