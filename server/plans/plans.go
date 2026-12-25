// Package plans is what an operator grants a product's workspaces by the name
// of (요금제): a plan is a set of grants with a name, a workspace is assigned
// one or is on the product's initial one, and the rule [Rule] wants each
// workspace granted what its plan says now.
//
// # As the plan says now
//
// Nothing is pinned. A plan changed is changed for every workspace on it,
// and another plan made the initial one is that of every workspace assigned
// none. A workspace that is to keep what it had is assigned a plan of its
// own, or given it by hand.
//
// # A grant given by hand wins
//
// While a grant an operator gave by hand -- a contract's, a trial's -- is in
// force of a key, the rule wants none of it, whatever the plan says and
// whichever of the two is the greater. One given with an end is followed by
// the plan's from where it ends, given ahead, so that the key is never
// without a grant in between.
//
// # At once, and again by the loop
//
// What changes here is followed at once for what it touches
// ([grants.Grants.Touch]), and so are a workspace arrived and a grant given
// by hand or ended. The loop that keeps grants (`levyan.grants.renew`)
// follows the rule each pass whatever became of that: a process that died in
// between, a workspace first heard of by its readings.
//
// # Grants, and no money
//
// A plan has no fee and includes nothing of a meter: what a workspace is
// billed is its meters' prices, on any plan. Whether it should is an open
// question, the owner's (docs/design.md §17).
package plans

import (
	"context"
	"slices"
	"strings"
	"uuid"

	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/ent/dialect/sql"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/internal/ent"
	entplan "github.com/lesomnus/levyan/internal/ent/plan"
	enttenant "github.com/lesomnus/levyan/internal/ent/tenant"
	entworkspace "github.com/lesomnus/levyan/internal/ent/workspace"
	"github.com/lesomnus/levyan/server/grants"
	"github.com/lesomnus/levyan/server/ledger"
)

// Plans makes up products' plans and assigns them, through S, as the operator
// the context is framed as ([Layer]).
type Plans struct {
	// S is the stack every write goes through: the deployment's own.
	S levyan.Server

	// Drv is what a transaction is begun on, and Dialect what it speaks.
	Drv     dialect.Driver
	Dialect string

	// Grants is what follows the rule at once, for what a write here
	// touches.
	Grants *grants.Grants
}

// tx runs `f` in one transaction -- the stack and an ent client on it -- that
// holds product `product`'s row first, so that two writes of its plans are
// one after the other: which is the initial one, and whether one a workspace
// is assigned is erased, are read and written as one.
func (p Plans) tx(ctx context.Context, product pdid.Id, f func(s levyan.Server, db *ent.Client) error) error {
	tdrv, tx, err := dialect.BeginTx(ctx, p.Drv)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	s, err := enttx.Rebind(p.S, tdrv)
	if err != nil {
		return err
	}
	db := ent.NewClient(ent.Driver(tdrv))
	if p.Dialect == config.DialectPostgres {
		q := db.Tenant.Query().Where(enttenant.Id(product.Uuid()))
		q.Modify(func(s *sql.Selector) { s.For(sql.LockNoKeyUpdate) })
		if _, err := q.Ids(ctx); err != nil {
			return err
		}
	}
	if err := f(s, db); err != nil {
		return err
	}

	return tx.Commit()
}

// Find is the plan `alias` of `product`.
func Find(ctx context.Context, db *ent.Client, product pdid.Id, alias string) (*ent.Plan, error) {
	v, err := db.Plan.Query().
		Where(entplan.TenantId(product.Uuid()), entplan.Alias(strings.TrimSpace(alias)), entplan.DateErasedIsNil()).
		Only(ctx)
	if ent.IsNotFound(err) {
		return nil, status.Errorf(codes.NotFound, "the product has no plan %q", alias)
	}

	return v, err
}

// Of is the plan workspace `ws` is on: the one it was assigned, or its
// product's initial one, or nil when it is on none.
func Of(ctx context.Context, db *ent.Client, ws *ent.Workspace) (*ent.Plan, error) {
	q := db.Plan.Query().Where(entplan.TenantId(ws.TenantId), entplan.DateErasedIsNil())
	if ws.PlanId != (uuid.UUID{}) {
		q.Where(entplan.Id(ws.PlanId))
	} else {
		q.Where(entplan.Initial(true))
	}
	v, err := q.First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}

	return v, err
}

// Add makes up a plan of `product`: `v`'s alias, name, description and
// grants, and whether it is the initial one, which another then no longer is.
func (p Plans) Add(ctx context.Context, product pdid.Id, v *levyan.Plan) (*levyan.Plan, error) {
	var out *levyan.Plan
	err := p.tx(ctx, product, func(s levyan.Server, db *ent.Client) error {
		if v.GetInitial() {
			if err := uninitial(ctx, s, db, product, uuid.UUID{}); err != nil {
				return err
			}
		}

		req := levyan.PlanAddRequest_builder{
			Tenant:  levyan.TenantRef_builder{Id: product.Bytes()}.Build(),
			Alias:   v.GetAlias(),
			Name:    v.GetName(),
			Desc:    v.GetDesc(),
			Initial: v.GetInitial(),
		}.Build()
		if len(v.GetGrants().GetGrants()) > 0 {
			req.SetGrants(v.GetGrants())
		}

		var err error
		out, err = s.Plan().Add(ctx, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !v.GetInitial() {
		// Nobody is on it yet.
		return out, nil
	}

	return out, p.follow(ctx, product)
}

// Change is what [Plans.Set] changes of a plan: what is nil is left as it is.
type Change struct {
	Name *string
	Desc *string

	// Gives is what it grants from now on, in place of what it granted of
	// each key, and Drops the keys it grants no longer: each one it does. What
	// neither names it goes on granting.
	Gives []*levyan.PlanGrant
	Drops []string

	// Initial is whether it is the initial one. Made so, another no longer
	// is; made not so, the product has none.
	Initial *bool
}

// Set changes plan `alias` of `product`, for every workspace on it.
func (p Plans) Set(ctx context.Context, product pdid.Id, alias string, c Change) (*levyan.Plan, error) {
	var out *levyan.Plan
	err := p.tx(ctx, product, func(s levyan.Server, db *ent.Client) error {
		v, err := Find(ctx, db, product, alias)
		if err != nil {
			return err
		}
		if c.Initial != nil && *c.Initial {
			if err := uninitial(ctx, s, db, product, v.Id); err != nil {
				return err
			}
		}

		req := levyan.PlanPatchRequest_builder{
			Ref:              levyan.PlanRef_builder{Id: v.Id[:]}.Build(),
			Name:             c.Name,
			Desc:             c.Desc,
			Initial:          c.Initial,
			DateUpdatedForce: proto.Bool(true),
		}.Build()
		if len(c.Gives) > 0 || len(c.Drops) > 0 {
			gs, err := changed(v.Grants.GetGrants(), c)
			if err != nil {
				return err
			}
			if len(gs) == 0 {
				req.SetGrantsNull(true)
			} else {
				req.SetGrants(levyan.PlanGrants_builder{Grants: gs}.Build())
			}
		}
		out, err = s.Plan().Patch(ctx, req)
		return err
	})
	if err != nil {
		return nil, err
	}

	return out, p.follow(ctx, product)
}

// changed is what a plan that granted `was` grants once `c` is made of it, in
// the order it had them, and what is new after.
func changed(was []*levyan.PlanGrant, c Change) ([]*levyan.PlanGrant, error) {
	of := func(key string) func(*levyan.PlanGrant) bool {
		return func(g *levyan.PlanGrant) bool { return g.GetKey() == key }
	}

	out := slices.Clone(was)
	for _, k := range c.Drops {
		if !slices.ContainsFunc(was, of(k)) {
			return nil, status.Errorf(codes.InvalidArgument, "the plan grants no %s to drop", k)
		}
		if slices.ContainsFunc(c.Gives, of(k)) {
			return nil, status.Errorf(codes.InvalidArgument, "%s is dropped and granted at once", k)
		}
		out = slices.DeleteFunc(out, of(k))
	}
	n := len(out)
	for _, g := range c.Gives {
		// Of a key named twice the second is put beside the first, for
		// [Layer] to refuse.
		if i := slices.IndexFunc(out[:n], of(g.GetKey())); i >= 0 && !slices.Contains(c.Gives, out[i]) {
			out[i] = g
			continue
		}
		out = append(out, g)
	}

	return out, nil
}

// uninitial has no plan of `product` the initial one, but for `but`.
func uninitial(ctx context.Context, s levyan.Server, db *ent.Client, product pdid.Id, but uuid.UUID) error {
	ids, err := db.Plan.Query().
		Where(entplan.TenantId(product.Uuid()), entplan.Initial(true), entplan.DateErasedIsNil(), entplan.IdNEQ(but)).
		Ids(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.Plan().Patch(ctx, levyan.PlanPatchRequest_builder{
			Ref:              levyan.PlanRef_builder{Id: id[:]}.Build(),
			Initial:          proto.Bool(false),
			DateUpdatedForce: proto.Bool(true),
		}.Build()); err != nil {
			return err
		}
	}

	return nil
}

// Erase erases plan `alias` of `product`: none a workspace is assigned, nor
// the initial one, since what either is granted would end with it unsaid.
func (p Plans) Erase(ctx context.Context, product pdid.Id, alias string) error {
	return p.tx(ctx, product, func(s levyan.Server, db *ent.Client) error {
		v, err := Find(ctx, db, product, alias)
		if err != nil {
			return err
		}
		if v.Initial {
			return status.Errorf(codes.FailedPrecondition, "%s is the initial plan, of every workspace assigned none: make another the initial one, or none, first", v.Alias)
		}
		n, err := db.Workspace.Query().Where(entworkspace.TenantId(product.Uuid()), entworkspace.PlanId(v.Id)).Count(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			return status.Errorf(codes.FailedPrecondition, "%d workspaces are assigned %s: assign them another, or none, first", n, v.Alias)
		}

		_, err = s.Plan().Erase(ctx, levyan.PlanRef_builder{Id: v.Id[:]}.Build())
		return err
	})
}

// Assign has workspace `key` of `product` on plan `alias`, from now; the empty
// alias is none of its own, which is the product's initial one. A workspace
// levyan has heard nothing of is refused, and so is one destroyed.
func (p Plans) Assign(ctx context.Context, product, key pdid.Id, alias string) error {
	var ws uuid.UUID
	err := p.tx(ctx, product, func(s levyan.Server, db *ent.Client) error {
		w, err := db.Workspace.Query().Where(entworkspace.TenantId(product.Uuid()), entworkspace.Key(key.Bytes())).Only(ctx)
		if ent.IsNotFound(err) {
			return status.Errorf(codes.NotFound, "workspace %s has not arrived: levyan has heard nothing of it", key)
		}
		if err != nil {
			return err
		}
		ws = w.Id

		req := levyan.WorkspacePatchRequest_builder{Ref: levyan.WorkspaceRef_builder{Id: ws[:]}.Build()}.Build()
		if strings.TrimSpace(alias) == "" {
			if w.PlanId == (uuid.UUID{}) {
				return nil
			}
			req.SetPlanNull(true)
		} else {
			d, err := ledger.Destroyed(ctx, db, product.Uuid(), ws)
			if err != nil {
				return err
			}
			if _, gone := d[ws]; gone {
				return status.Errorf(codes.FailedPrecondition, "workspace %s was destroyed, and is given nothing", key)
			}
			v, err := Find(ctx, db, product, alias)
			if err != nil {
				return err
			}
			if w.PlanId == v.Id {
				return nil
			}
			req.SetPlan(levyan.PlanRef_builder{Id: v.Id[:]}.Build())
		}

		_, err = s.Workspace().Patch(ctx, req)
		return err
	})
	if err != nil {
		return err
	}

	return p.follow(ctx, product, ws)
}

// follow follows the rule at once for `ws`, or for every workspace of
// `product`. What was written stands whatever comes of it, so a failure says
// so.
func (p Plans) follow(ctx context.Context, product pdid.Id, ws ...uuid.UUID) error {
	if err := p.Grants.Touch(ctx, product.Uuid(), ws...); err != nil {
		return status.Errorf(codes.Aborted, "the plan is written, and not every workspace is granted what it says yet, which the loop does at its next pass: %s", err)
	}

	return nil
}
