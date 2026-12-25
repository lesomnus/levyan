package plans_test

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/lesomnus/payday/entitle"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	levyan "github.com/lesomnus/levyan"
	levyanv1 "github.com/lesomnus/levyan/api/levyan/v1"
	"github.com/lesomnus/levyan/internal/ent"
	entaudit "github.com/lesomnus/levyan/internal/ent/audit"
	entgrant "github.com/lesomnus/levyan/internal/ent/grant"
	entworkspace "github.com/lesomnus/levyan/internal/ent/workspace"
	"github.com/lesomnus/levyan/internal/levyantest"
	"github.com/lesomnus/levyan/server/grants"
	"github.com/lesomnus/levyan/server/plans"
)

const day = 24 * time.Hour

var t0 = time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)

type world struct {
	*levyantest.World
	t *testing.T

	// op is an operator, and product what flux calls levyan as.
	op      context.Context
	product context.Context
	conn    *grpc.ClientConn
	flux    *levyan.Tenant
	p       pdid.Id
}

func setup(t *testing.T) world {
	t.Helper()
	w := levyantest.New(t)
	w.At(t0)
	flux := w.Product("flux")
	p, err := pdid.From(flux.GetId())
	w.X.NoError(err)
	key, _ := w.Key(flux, "flux-prod", nil)

	return world{World: w, t: t, op: w.Operator(context.Background(), "alice"), product: levyantest.As(context.Background(), key), conn: w.Serve(), flux: flux, p: p}
}

// arrive is a workspace of flux's that nobody in particular made, said to
// have arrived.
func (w world) arrive() pdid.Id {
	w.t.Helper()
	ws := levyantest.Tenant()
	_, err := levyanv1.NewWorkspaceServiceClient(w.conn).Arrive(w.product, levyanv1.ArriveRequest_builder{Workspace: ws.String()}.Build())
	w.X.NoError(err)
	return ws
}

func on(key string) *levyan.PlanGrant {
	return levyan.PlanGrant_builder{Key: key, On: proto.Bool(true)}.Build()
}

func limit(key string, n int64) *levyan.PlanGrant {
	return levyan.PlanGrant_builder{Key: key, Limit: proto.Int64(n)}.Build()
}

func unlimited(key string) *levyan.PlanGrant {
	return levyan.PlanGrant_builder{Key: key, Unlimited: proto.Bool(true)}.Build()
}

func (w world) add(alias string, initial bool, gs ...*levyan.PlanGrant) {
	w.t.Helper()
	_, err := w.S.Plans.Add(w.op, w.p, levyan.Plan_builder{
		Alias: alias, Name: alias + " plan", Initial: initial, Grants: levyan.PlanGrants_builder{Grants: gs}.Build(),
	}.Build())
	w.X.NoError(err)
}

func (w world) set(alias string, c plans.Change) {
	w.t.Helper()
	_, err := w.S.Plans.Set(w.op, w.p, alias, c)
	w.X.NoError(err)
}

func (w world) grants(ws pdid.Id) []*ent.Grant {
	w.t.Helper()
	vs, err := w.S.Ent.Grant.Query().
		Where(entgrant.HasWorkspaceWith(entworkspace.Key(ws.Bytes()))).
		Order(ent.Asc(entgrant.FieldDateCreated), ent.Asc(entgrant.FieldId)).
		All(context.Background())
	w.X.NoError(err)
	return vs
}

// has is what `ws` is given of each key at `at`, as payday's copy at the
// product decides it.
func (w world) has(ws pdid.Id, at time.Time) map[string]entitle.Value {
	w.t.Helper()
	rows := []entitle.Row{}
	keys := map[string]bool{}
	for _, g := range w.grants(ws) {
		keys[g.Key] = true
		rows = append(rows, entitle.Row{Key: g.Key, Grant: g.Id[:], Value: grants.Value(g.Proto()), DateEffective: g.DateEffective, DateExpired: g.DateExpired})
	}
	out := map[string]entitle.Value{}
	for k := range keys {
		if v := entitle.Decide(k, rows, at); v.Grant != nil {
			out[k] = v.Value
		}
	}
	return out
}

type gives = map[string]entitle.Value

// A workspace assigned no plan is on the product's initial one, from when it
// arrives; assigned another it is granted what that says, and none of what it
// does not; and a plan changed is changed for every workspace on it, at once.
func TestAWorkspaceIsGrantedWhatItsPlanSays(t *testing.T) {
	w := setup(t)
	x := w.X
	now := func() time.Time { return w.S.Clock() }

	early := w.arrive()
	x.Empty(w.has(early, now()), "no plan at all grants nothing")

	w.add("free", true, limit("flux.quota.events", 1000))
	x.Equal(gives{"flux.quota.events": entitle.Limited(1000)}, w.has(early, now()), "a workspace there already is on the initial plan too")
	w.add("pro", false, on("flux.files"), limit("flux.quota.events", 100000), unlimited("flux.quota.boards"))
	ws := w.arrive()
	x.Equal(gives{"flux.quota.events": entitle.Limited(1000)}, w.has(ws, now()), "as it arrives")

	x.NoError(w.S.Plans.Assign(w.op, w.p, ws, "pro"))
	pro := gives{"flux.files": entitle.On, "flux.quota.events": entitle.Limited(100000), "flux.quota.boards": entitle.Unlimited}
	x.Equal(pro, w.has(ws, now()))
	x.Equal(gives{"flux.quota.events": entitle.Limited(1000)}, w.has(early, now()), "and nobody else")
	n := len(w.grants(ws))
	x.NoError(w.S.Plans.Assign(w.op, w.p, ws, "pro"))
	x.NoError(w.S.Grants.Pass(context.Background()))
	x.Len(w.grants(ws), n, "the same again gives nothing again")

	// A plan changed: raised, added to and taken from.
	w.At(t0.Add(day))
	w.set("pro", plans.Change{Gives: []*levyan.PlanGrant{limit("flux.quota.events", 200000), on("flux.export")}, Drops: []string{"flux.files"}})
	x.Equal(gives{"flux.export": entitle.On, "flux.quota.events": entitle.Limited(200000), "flux.quota.boards": entitle.Unlimited}, w.has(ws, now()))

	// Another initial plan is that of every workspace assigned none, and of
	// no workspace that is; and a product has one at most.
	w.add("trial", true, on("flux.files"))
	x.Equal(gives{"flux.files": entitle.On}, w.has(early, now()))
	x.Len(w.has(ws, now()), 3)
	initial := 0
	vs, err := w.S.Ent.Plan.Query().All(w.op)
	x.NoError(err)
	for _, v := range vs {
		if v.Initial {
			initial++
			x.Equal("trial", v.Alias)
		}
	}
	x.Equal(1, initial)

	x.NoError(w.S.Plans.Assign(w.op, w.p, ws, ""))
	x.Equal(gives{"flux.files": entitle.On}, w.has(ws, now()))
	w.set("trial", plans.Change{Initial: proto.Bool(false)})
	x.Empty(w.has(ws, now()), "on no plan")
	x.Empty(w.has(early, now()))
}

// The product is told the grants as they change, and which plan a workspace
// is on by its name.
func TestAProductIsToldThePlansName(t *testing.T) {
	w := setup(t)
	x := w.X
	ws := w.arrive()
	usage := func() *levyanv1.Usage {
		res, err := levyanv1.NewBillingServiceClient(w.conn).GetUsage(w.product, levyanv1.GetUsageRequest_builder{Workspace: ws.String()}.Build())
		x.NoError(err)
		return res.GetUsage()
	}
	x.False(usage().HasPlan())

	w.add("free", true)
	x.Equal("free", usage().GetPlan().GetAlias())
	w.add("pro", false, on("flux.files"))
	x.NoError(w.S.Plans.Assign(w.op, w.p, ws, "pro"))
	x.Equal("pro plan", usage().GetPlan().GetName())
	x.Empty(usage().GetLines(), "and it bills nothing")

	res, err := pdpb.NewGrantServiceClient(w.conn).List(w.product, &pdpb.GrantListRequest{})
	x.NoError(err)
	x.Len(res.GetItems(), 1)
	x.Equal("flux.files", res.GetItems()[0].GetKey())

	// A rule's grant is the deployment's, whoever's call it came of: an
	// arrival's is no product key's.
	w.add("open", true, on("flux.open"))
	other := w.arrive()
	g := w.grants(other)[0]
	a, err := w.S.Ent.Audit.Query().Where(entaudit.ObjectId(g.Id)).First(w.op)
	x.NoError(err)
	x.True(pdid.Id(a.ActorId).IsZero())
}

// While a grant given by hand gives a key, the plan does not, whichever is
// the greater; ended, the plan's is given again at once. One that says when
// it ends is followed by the plan's from then, so that the key is never
// without one.
func TestAGrantGivenByHandWinsOverThePlans(t *testing.T) {
	w := setup(t)
	x := w.X
	const key = "flux.quota.events"
	w.add("free", true, limit(key, 1000), on("flux.files"))
	ws := w.arrive()
	give := func(n int64, until time.Time) pdid.Id {
		v, err := w.S.Grants.Give(w.op, grants.Give{Product: w.p, Workspace: ws, Key: key, Value: entitle.Limited(n), Until: until, Source: levyan.GrantSource_GRANT_SOURCE_CONTRACT, Replace: true})
		x.NoError(err)
		return pdid.Id(v.GetId())
	}
	of := func(at time.Time) int64 {
		n, _ := w.has(ws, at)[key].Number()
		return n
	}
	plan := func() []*ent.Grant {
		out := []*ent.Grant{}
		for _, g := range w.grants(ws) {
			if g.Rule == plans.RuleName && g.Key == key && (g.Renews || g.DateExpired.After(w.S.Clock())) {
				out = append(out, g)
			}
		}
		return out
	}

	w.At(t0.Add(time.Hour))
	hand := give(10, time.Time{})
	x.Equal(int64(10), of(t0.Add(time.Hour)), "less than the plan's, and it wins")
	x.Empty(plan())
	x.NoError(w.S.Grants.Pass(context.Background()))
	x.Empty(plan(), "the loop wants none of it either")
	w.set("free", plans.Change{Gives: []*levyan.PlanGrant{limit(key, 2000)}})
	x.Equal(int64(10), of(t0.Add(time.Hour)))

	w.At(t0.Add(2 * time.Hour))
	_, err := w.S.Grants.End(w.op, hand)
	x.NoError(err)
	x.Equal(int64(2000), of(t0.Add(2*time.Hour)))

	// Until a moment of its own.
	w.At(t0.Add(3 * time.Hour))
	end := t0.Add(5 * day)
	hand = give(50000, end)
	x.Equal(int64(50000), of(t0.Add(3*time.Hour)))
	x.Equal(int64(50000), of(end.Add(-time.Microsecond)))
	x.Equal(int64(2000), of(end), "the plan's from where it ends, with no loop in between")
	w.At(t0.Add(4 * time.Hour))
	w.set("free", plans.Change{Gives: []*levyan.PlanGrant{limit(key, 3000)}})
	x.Equal(int64(50000), of(t0.Add(4*time.Hour)), "a plan changed meanwhile does not begin over it")
	x.Equal(int64(3000), of(end), "and is what follows it")
	x.Len(plan(), 1)
	id := plan()[0].Id
	w.At(end.Add(time.Hour))
	x.NoError(w.S.Grants.Pass(context.Background()))
	x.Len(plan(), 1)
	x.Equal(id, plan()[0].Id, "and it goes on being that one")
	x.True(plan()[0].Renews)

	// Ended before its end, the plan's is given now rather than then.
	hand = give(7, end.Add(3*day))
	x.Equal(int64(7), of(end.Add(time.Hour)))
	w.At(end.Add(2 * time.Hour))
	_, err = w.S.Grants.End(w.op, hand)
	x.NoError(err)
	x.Equal(int64(3000), of(end.Add(2*time.Hour)))
	x.Len(plan(), 1, "the one that was to come is taken back")

	x.Equal(entitle.On, w.has(ws, end.Add(2*time.Hour))["flux.files"], "and another key is none of it")
}

// What is written of no call of the API's -- a workspace first heard of by
// its readings -- the loop gives its plan's at its next pass.
func TestTheLoopIsTheBackstop(t *testing.T) {
	w := setup(t)
	x := w.X
	w.add("free", true, on("flux.files"))
	w.Meter(w.flux, "flux.files.bytes", "By", levyan.MeterKind_METER_KIND_STOCK, levyan.Aggregation_AGGREGATION_LAST)
	ws := levyantest.Tenant()
	_, err := levyanv1.NewMeteringServiceClient(w.conn).Record(w.product, levyanv1.RecordRequest_builder{Readings: []*levyanv1.Reading{
		levyanv1.Reading_builder{Workspace: ws.String(), Meter: "flux.files.bytes", DateMeasured: timestamppb.New(t0), Value: 1, Unit: "By"}.Build(),
	}}.Build())
	x.NoError(err)
	x.Empty(w.has(ws, t0))
	x.NoError(w.S.Grants.Pass(context.Background()))
	x.Equal(gives{"flux.files": entitle.On}, w.has(ws, t0))
}

// A workspace destroyed is granted nothing of any plan, and is assigned none;
// what it had goes as it is said.
func TestADestroyedWorkspaceIsOnNoPlan(t *testing.T) {
	w := setup(t)
	x := w.X
	w.add("free", true, on("flux.files"))
	ws := w.arrive()
	w.At(t0.Add(day))
	_, err := w.S.Payers.Destroy(context.Background(), w.p, ws, t0.Add(day))
	x.NoError(err)
	x.NoError(w.S.Grants.Pass(context.Background()))
	x.Empty(w.has(ws, t0.Add(day)))
	x.Equal(codes.FailedPrecondition, status.Code(w.S.Plans.Assign(w.op, w.p, ws, "free")))
}

// A plan is an operator's alone; grants each key once, and something; never
// what restricts a workspace; and is erased once nothing is on it.
func TestWhatAPlanMayBe(t *testing.T) {
	w := setup(t)
	x := w.X
	add := func(ctx context.Context, gs ...*levyan.PlanGrant) codes.Code {
		_, err := w.S.Plans.Add(ctx, w.p, levyan.Plan_builder{Alias: "pro", Grants: levyan.PlanGrants_builder{Grants: gs}.Build()}.Build())
		return status.Code(err)
	}
	x.Equal(codes.PermissionDenied, add(context.Background(), on("flux.files")))
	for what, gs := range map[string][]*levyan.PlanGrant{
		"restricts":      {on("flux.restricted")},
		"read-only":      {on("flux.readonly")},
		"twice":          {on("flux.files"), limit("flux.files", 1)},
		"not a key":      {on("files")},
		"less than none": {limit("flux.quota.events", -1)},
		"off":            {levyan.PlanGrant_builder{Key: "flux.files", On: proto.Bool(false)}.Build()},
		"nothing":        {levyan.PlanGrant_builder{Key: "flux.files"}.Build()},
	} {
		x.Equal(codes.InvalidArgument, add(w.op, gs...), what)
	}
	x.Equal(codes.OK, add(w.op, on("flux.files"), limit("flux.quota.events", 0)))
	x.Equal(codes.AlreadyExists, add(w.op))

	set := func(c plans.Change) codes.Code {
		_, err := w.S.Plans.Set(w.op, w.p, "pro", c)
		return status.Code(err)
	}
	x.Equal(codes.InvalidArgument, set(plans.Change{Gives: []*levyan.PlanGrant{on("flux.restricted")}}))
	x.Equal(codes.InvalidArgument, set(plans.Change{Gives: []*levyan.PlanGrant{on("flux.a"), on("flux.a")}}))
	x.Equal(codes.InvalidArgument, set(plans.Change{Gives: []*levyan.PlanGrant{on("flux.files"), unlimited("flux.files")}}), "of a key it grants already")
	x.Equal(codes.InvalidArgument, set(plans.Change{Drops: []string{"flux.fils"}}), "a key it does not grant")

	ws := w.arrive()
	x.Equal(codes.NotFound, status.Code(w.S.Plans.Assign(w.op, w.p, ws, "max")))
	x.Equal(codes.NotFound, status.Code(w.S.Plans.Assign(w.op, w.p, levyantest.Tenant(), "pro")), "a workspace levyan has heard nothing of")
	x.Equal(codes.PermissionDenied, status.Code(w.S.Plans.Assign(context.Background(), w.p, ws, "pro")))

	// Another product's plan is none of this one's workspaces', past Assign
	// too.
	loft := pdid.Id(w.Product("loft").GetId())
	v, err := w.S.Plans.Add(w.op, loft, levyan.Plan_builder{Alias: "loft-pro", Grants: levyan.PlanGrants_builder{Grants: []*levyan.PlanGrant{on("flux.restricted")}}.Build()}.Build())
	x.NoError(err, "what restricts another product restricts this one nothing")
	x.Equal(codes.NotFound, status.Code(w.S.Plans.Assign(w.op, w.p, ws, "loft-pro")))
	_, err = w.S.Ungated.Workspace().Patch(w.op, levyan.WorkspacePatchRequest_builder{
		Ref:  levyan.WorkspaceRef_builder{Id: w.workspace(ws)}.Build(),
		Plan: levyan.PlanRef_builder{Id: v.GetId()}.Build(),
	}.Build())
	x.Equal(codes.InvalidArgument, status.Code(err))

	x.NoError(w.S.Plans.Assign(w.op, w.p, ws, "pro"))
	x.Equal(codes.FailedPrecondition, status.Code(w.S.Plans.Erase(w.op, w.p, "pro")), "a workspace is assigned it")
	x.NoError(w.S.Plans.Assign(w.op, w.p, ws, ""))
	w.set("pro", plans.Change{Initial: proto.Bool(true)})
	x.Equal(codes.FailedPrecondition, status.Code(w.S.Plans.Erase(w.op, w.p, "pro")), "the initial one")
	w.set("pro", plans.Change{Initial: proto.Bool(false)})
	x.NoError(w.S.Plans.Erase(w.op, w.p, "pro"))
	x.Equal(codes.OK, add(w.op), "its alias is free again, and a plan may grant nothing")
}

func (w world) workspace(ws pdid.Id) []byte {
	w.t.Helper()
	v, err := w.S.Ent.Workspace.Query().Where(entworkspace.Key(ws.Bytes())).Only(w.op)
	w.X.NoError(err)
	return v.Id[:]
}

// late is the rule as a pass of the loop follows it that something else is
// written behind the back of: once, after it has read what it wants.
type late struct {
	plans.Rule
	then *func()
}

func (r late) Want(ctx context.Context, db *ent.Client, product uuid.UUID, now time.Time) ([]grants.Want, error) {
	out, err := r.Rule.Want(ctx, db, product, now)
	if f := *r.then; f != nil {
		*r.then = nil
		f()
	}
	return out, err
}

// What a pass of the loop read before a plan was changed never undoes the
// change, which was followed at once: neither gives again what the plan said,
// nor ends what it says now.
func TestAPassThatReadBeforeAChangeDoesNotUndoIt(t *testing.T) {
	w := setup(t)
	x := w.X
	const key = "flux.quota.events"
	w.add("free", true, limit(key, 1), on("flux.files"))
	ws := w.arrive()
	w.set("free", plans.Change{Gives: []*levyan.PlanGrant{limit(key, 2)}, Drops: []string{"flux.files"}})

	then := func() {
		w.set("free", plans.Change{Gives: []*levyan.PlanGrant{limit(key, 3), on("flux.export")}})
	}
	x.NoError(w.S.Grants.Follow(context.Background(), late{then: &then}))
	x.Equal(gives{key: entitle.Limited(3), "flux.export": entitle.On}, w.has(ws, t0))
}

// A plan changed as the loop follows it, and as grants are given by hand and
// ended, leaves every workspace with what the plan says last and one grant of
// it: what a pass read before a change never undoes it.
func TestAPlanChangedWhileItIsFollowed(t *testing.T) {
	w := setup(t)
	x := w.X
	const key = "flux.quota.events"
	w.add("free", true, limit(key, 1))
	all := []pdid.Id{}
	for range 5 {
		all = append(all, w.arrive())
	}

	const last = 12
	var g errgroup.Group
	g.Go(func() error {
		for i := range last {
			if _, err := w.S.Plans.Set(w.op, w.p, "free", plans.Change{Gives: []*levyan.PlanGrant{limit(key, int64(i+2))}}); err != nil {
				return err
			}
		}
		return nil
	})
	g.Go(func() error {
		for range last {
			if err := w.S.Grants.Follow(context.Background()); err != nil {
				return err
			}
		}
		return nil
	})
	g.Go(func() error {
		for range last {
			v, err := w.S.Grants.Give(w.op, grants.Give{Product: w.p, Workspace: all[0], Key: key, Value: entitle.Unlimited, Source: levyan.GrantSource_GRANT_SOURCE_TRIAL})
			if err != nil {
				return err
			}
			if _, err := w.S.Grants.End(w.op, pdid.Id(v.GetId())); err != nil {
				return err
			}
		}
		return nil
	})
	x.NoError(g.Wait())

	for _, ws := range all {
		live := []*ent.Grant{}
		for _, g := range w.grants(ws) {
			if g.Renews || g.DateExpired.After(t0) {
				live = append(live, g)
			}
		}
		x.Len(live, 1)
		x.Equal(int64(last+1), live[0].Limit)
	}
}

// A product's own key makes up no plan, changes none and assigns none, by the
// commands' path or by the stack its calls go through.
func TestAProductSaysNothingOfPlans(t *testing.T) {
	w := setup(t)
	x := w.X
	w.add("free", true, limit("flux.quota.events", 1))
	w.add("pro", false, unlimited("flux.quota.events"))
	ws := w.arrive()

	_, key := w.Key(w.flux, "flux-other", nil)
	id, err := pdid.From(key.GetId())
	x.NoError(err)
	product := frame.Into(context.Background(), frame.New(id, w.p, frame.Whole()).WithScope(frame.Only(w.p)).WithRow(key))
	denied := func(err error, what string) {
		t.Helper()
		x.Equal(codes.PermissionDenied, status.Code(err), "%s: %v", what, err)
	}

	_, err = w.S.Plans.Add(product, w.p, levyan.Plan_builder{Alias: "mine", Grants: levyan.PlanGrants_builder{Grants: []*levyan.PlanGrant{on("flux.files")}}.Build()}.Build())
	denied(err, "add")
	_, err = w.S.Plans.Set(product, w.p, "free", plans.Change{Gives: []*levyan.PlanGrant{unlimited("flux.quota.events")}})
	denied(err, "set")
	denied(w.S.Plans.Erase(product, w.p, "pro"), "erase")
	denied(w.S.Plans.Assign(product, w.p, ws, "pro"), "assign")

	pro, err := plans.Find(w.op, w.S.Ent, w.p, "pro")
	x.NoError(err)
	ref := levyan.WorkspaceRef_builder{Id: w.workspace(ws)}.Build()
	_, err = w.S.Walled.Workspace().Patch(product, levyan.WorkspacePatchRequest_builder{Ref: ref, Plan: levyan.PlanRef_builder{Id: pro.Id[:]}.Build()}.Build())
	denied(err, "assign, past the command")
	_, err = w.S.Walled.Workspace().Patch(product, levyan.WorkspacePatchRequest_builder{Ref: ref, PlanNull: proto.Bool(true)}.Build())
	denied(err, "unassign, past the command")
	_, err = w.S.Walled.Plan().Patch(product, levyan.PlanPatchRequest_builder{Ref: levyan.PlanRef_builder{Id: pro.Id[:]}.Build(), Initial: proto.Bool(true)}.Build())
	denied(err, "change, past the command")

	// And over the wire: neither service is one a product may call.
	_, err = levyan.NewWorkspaceServiceClient(w.conn).Patch(w.product, levyan.WorkspacePatchRequest_builder{Ref: ref, Plan: levyan.PlanRef_builder{Id: pro.Id[:]}.Build()}.Build())
	x.Error(err)
	_, err = levyan.NewPlanServiceClient(w.conn).Get(w.product, levyan.PlanGetRequest_builder{Ref: levyan.PlanRef_builder{Id: pro.Id[:]}.Build()}.Build())
	x.Error(err)

	x.Equal(gives{"flux.quota.events": entitle.Limited(1)}, w.has(ws, t0))
}
