package payers_test

import (
	"testing"
	"time"
	"uuid"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	levyan "github.com/lesomnus/levyan"
	entworkspace "github.com/lesomnus/levyan/internal/ent/workspace"
	"github.com/lesomnus/levyan/internal/levyantest"
	"github.com/lesomnus/levyan/server/billing"
	"github.com/lesomnus/levyan/server/payers"
)

func (w world) row(ws pdid.Id) uuid.UUID {
	w.t.Helper()
	v, err := w.S.Ent.Workspace.Query().Where(entworkspace.Key(ws.Bytes())).Only(w.ctx)
	w.X.NoError(err)
	return v.Id
}

func (w world) since(ws pdid.Id) time.Time {
	w.t.Helper()
	at, ok, err := billing.Rater{Db: w.S.Ent}.Since(w.ctx, w.p.Uuid(), w.row(ws))
	w.X.NoError(err)
	w.X.True(ok)
	return at.UTC()
}

// A workspace nobody in particular made arrives with no creator: it is there,
// from when it was made, nobody pays for it, and that restricts nothing. Said
// again it changes nothing; said with a creator, the creator pays as they
// would have.
func TestAWorkspaceNobodyMadeArrives(t *testing.T) {
	w := setup(t)
	x := pdtest.NewX(t)
	ws := levyantest.Tenant()

	for range 2 {
		st, err := w.payers().Arrive(w.ctx, w.p, ws, pdid.Nil, on(1, 3))
		x.NoError(err)
		x.Nil(st.Current)
		x.Nil(st.Next)
		x.False(st.Payerless(), "it never had a payer")
	}
	x.Equal(on(1, 3), w.since(ws))
	_, err := w.payers().Arrive(w.ctx, w.p, levyantest.Tenant(), pdid.Nil, on(2, 1))
	x.Equal(codes.InvalidArgument, status.Code(err), "made ahead of now")

	// Long past any grace, it is restricted by nothing.
	w.At(on(12, 1))
	x.NoError(w.S.Grants.Follow(w.ctx))
	n, err := w.S.Ent.Grant.Query().Count(w.ctx)
	x.NoError(err)
	x.Zero(n)

	// What becomes of it is heard, with nothing measured of it.
	_, err = w.payers().Close(w.ctx, w.p, ws, on(1, 2))
	x.Equal(codes.InvalidArgument, status.Code(err), "before it arrived")
	_, err = w.payers().Close(w.ctx, w.p, ws, on(2, 2))
	x.NoError(err)

	a := levyantest.Account()
	st, err := w.payers().Arrive(w.ctx, w.p, ws, a, on(1, 3))
	x.NoError(err)
	x.Equal(a, payer(st.Current))
	x.Equal(on(1, 3), st.Current.DateStart.UTC())

	// Destroyed, it is said again by an outbox late and is answered.
	gone := levyantest.Tenant()
	_, err = w.payers().Arrive(w.ctx, w.p, gone, pdid.Nil, on(1, 3))
	x.NoError(err)
	_, err = w.payers().Destroy(w.ctx, w.p, gone, on(3, 1))
	x.NoError(err)
	_, err = w.payers().Arrive(w.ctx, w.p, gone, pdid.Nil, on(1, 3))
	x.NoError(err)
}

// An operator sets who pays: from the start of the period, or from when the
// workspace began in it, while nobody has paid for any of it, and never of a
// period before; from its end once somebody has.
func TestAnOperatorSetsThePayer(t *testing.T) {
	w := setup(t)
	x := pdtest.NewX(t)
	op := w.Operator(w.ctx, "alice")

	a, b := levyantest.Account(), levyantest.Account()
	mine, other, theirs := w.account(a, "KR"), w.account(a, "US"), w.account(b, "KR")
	old, fresh := levyantest.Tenant(), levyantest.Tenant()
	_, err := w.payers().Arrive(w.ctx, w.p, old, pdid.Nil, on(1, 3))
	x.NoError(err)

	_, err = w.payers().Set(w.ctx, w.p, old, mine)
	x.Equal(codes.PermissionDenied, status.Code(err), "nobody but an operator sets it")
	_, err = w.payers().Set(op, w.p, levyantest.Tenant(), mine)
	x.Equal(codes.NotFound, status.Code(err), "a workspace levyan has heard nothing of")
	_, err = w.payers().Set(op, w.p, old, levyantest.Account())
	x.Equal(codes.NotFound, status.Code(err), "no such billing account")

	// Two months on.
	w.At(on(3, 15))
	_, err = w.payers().Arrive(w.ctx, w.p, fresh, pdid.Nil, on(3, 10))
	x.NoError(err)
	st, err := w.payers().Set(op, w.p, old, mine)
	x.NoError(err)
	x.Equal(a, payer(st.Current), "whoever the billing account is of")
	x.Equal(mine.Uuid(), st.Current.BillingAccountId)
	x.Equal(int32(levyan.LinkBegan_LINK_BEGAN_SET), st.Current.Began)
	x.Equal(on(3, 1), st.Current.DateStart.UTC(), "never of a period before this one")
	x.Equal(on(1, 3), w.since(old), "and it is the customer it was")

	_, err = w.payers().Offer(w.ctx, w.p, fresh, b)
	x.NoError(err)
	st, err = w.payers().Set(op, w.p, fresh, mine)
	x.NoError(err)
	x.Equal(on(3, 10), st.Current.DateStart.UTC(), "since it was made")
	x.Nil(st.Offer, "what was offered is withdrawn")

	// The same again is what it is; another is from the end of the period.
	again, err := w.payers().Set(op, w.p, old, mine)
	x.NoError(err)
	x.Equal(mine.Uuid(), again.Current.BillingAccountId)
	x.Nil(again.Next)
	st, err = w.payers().Set(op, w.p, old, other)
	x.NoError(err)
	x.Equal(mine.Uuid(), st.Current.BillingAccountId)
	x.Equal(other.Uuid(), st.Next.BillingAccountId)
	x.Equal(on(4, 1), st.Next.DateStart.UTC())
	st, err = w.payers().Set(op, w.p, old, theirs)
	x.NoError(err)
	x.Equal(b, payer(st.Next), "the last word is the one that counts")
	x.Equal(on(4, 1), st.Next.DateStart.UTC())

	// One who left in the period has paid for some of it: the next pays from
	// its end, and of a later one with no payer, from its start.
	_, err = w.payers().Leave(w.ctx, w.p, fresh, a)
	x.NoError(err)
	st, err = w.payers().Set(op, w.p, fresh, theirs)
	x.NoError(err)
	x.Nil(st.Current)
	x.Equal(on(4, 1), st.Next.DateStart.UTC())
	_, err = w.payers().Leave(w.ctx, w.p, fresh, b)
	x.NoError(err)
	w.At(on(6, 20))
	st, err = w.payers().Set(op, w.p, fresh, theirs)
	x.NoError(err)
	x.Equal(on(6, 1), st.Current.DateStart.UTC())

	// Neither an account roster says is gone, nor a workspace destroyed.
	x.NoError(w.payers().Depart(w.ctx, b, levyan.DepartureReason_DEPARTURE_REASON_SUSPENDED))
	_, err = w.payers().Set(op, w.p, old, theirs)
	x.Equal(codes.FailedPrecondition, status.Code(err))
	_, err = w.payers().Destroy(w.ctx, w.p, old, on(6, 19))
	x.NoError(err)
	_, err = w.payers().Set(op, w.p, old, mine)
	x.Equal(codes.FailedPrecondition, status.Code(err))
}

// A workspace nobody made whose first payer accepted an offer is the customer
// it was since it was made, as one whose payer an operator set is: what
// becomes of it before that payer begins is heard, and the periods before it
// are not from before it was a customer.
func TestAnAcceptedOfferIsNotWhenAWorkspaceNobodyMadeBegan(t *testing.T) {
	w := setup(t)
	x := pdtest.NewX(t)
	b := levyantest.Account()
	theirs := w.account(b, "KR")
	ws := levyantest.Tenant()
	_, err := w.payers().Arrive(w.ctx, w.p, ws, pdid.Nil, on(1, 3))
	x.NoError(err)

	w.At(on(3, 15))
	o, err := w.payers().Offer(w.ctx, w.p, ws, b)
	x.NoError(err)
	_, err = w.payers().Accept(w.ctx, w.p, b, pdid.Id(o.GetId()), theirs)
	x.NoError(err)
	x.Equal(on(4, 1), w.state(ws).Next.DateStart.UTC())
	x.Equal(on(1, 3), w.since(ws))

	_, err = w.payers().Destroy(w.ctx, w.p, ws, on(3, 14))
	x.NoError(err)
	x.Nil(w.state(ws).Next)
}

// A product whose clock is a little ahead says a workspace was made a little
// from now: levyan heard of it no later than now, so nothing takes it for one
// that is not there yet.
func TestAWorkspaceIsNotHeardOfAheadOfNow(t *testing.T) {
	w := setup(t)
	x := pdtest.NewX(t)
	ws := levyantest.Tenant()
	now := w.S.Clock()
	_, err := w.payers().Arrive(w.ctx, w.p, ws, pdid.Nil, now.Add(4*time.Minute))
	x.NoError(err)
	x.False(w.since(ws).After(now))
}

// Who pays is no product's to set, whichever stack its call would write by,
// and an operator sets it of the product they name alone.
func TestAProductSetsNoPayer(t *testing.T) {
	w := setup(t)
	x := pdtest.NewX(t)
	mine := w.account(levyantest.Account(), "KR")
	ws := levyantest.Tenant()
	_, err := w.payers().Arrive(w.ctx, w.p, ws, pdid.Nil, on(1, 3))
	x.NoError(err)

	_, key := w.Key(w.loft, "loft-prod", nil)
	id, err := pdid.From(key.GetId())
	x.NoError(err)
	product := frame.Into(w.ctx, frame.New(id, w.p, frame.Whole()).WithScope(frame.Only(w.p)).WithRow(key))
	for _, p := range []payers.Payers{w.payers(), w.payers().On(w.S.Walled)} {
		_, err = p.Set(product, w.p, ws, mine)
		x.Equal(codes.PermissionDenied, status.Code(err))
	}

	other, err := pdid.From(w.Product("flux").GetId())
	x.NoError(err)
	_, err = w.payers().Set(w.Operator(w.ctx, "alice"), other, ws, mine)
	x.Equal(codes.NotFound, status.Code(err), "another product's workspace")
	x.Nil(w.state(ws).Current)
}
