package plans

import (
	"context"
	"slices"
	"time"
	"uuid"

	"github.com/lesomnus/payday/entitle"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/internal/ent"
	entgrant "github.com/lesomnus/levyan/internal/ent/grant"
	entplan "github.com/lesomnus/levyan/internal/ent/plan"
	entworkspace "github.com/lesomnus/levyan/internal/ent/workspace"
	entworkspaceevent "github.com/lesomnus/levyan/internal/ent/workspaceevent"
	"github.com/lesomnus/levyan/server/grants"
)

// RuleName is what the rule's grants say they come from.
const RuleName = "plans"

// Rule is the rule that wants each workspace of a product granted what the
// plan it is on says: the one it was assigned, or the product's initial one,
// or nothing when there is neither. It wants nothing of a workspace destroyed
// (#14), and nothing of a key a grant given by hand gives while that is in
// force -- from where it ends, when it says where.
type Rule struct {
	// only is the workspaces it is asked of, and every one when nil.
	only []uuid.UUID
}

var _ grants.Touched = Rule{}

func (Rule) Name() string { return RuleName }

func (Rule) Of(ws ...uuid.UUID) grants.Rule { return Rule{only: ws} }

func (r Rule) Want(ctx context.Context, db *ent.Client, product uuid.UUID, now time.Time) ([]grants.Want, error) {
	ps, err := db.Plan.Query().
		Where(entplan.TenantId(product), entplan.DateErasedIsNil()).
		Order(ent.Asc(entplan.FieldDateCreated), ent.Asc(entplan.FieldId)).
		All(ctx)
	if err != nil || len(ps) == 0 {
		return nil, err
	}
	var initial *ent.Plan
	plans := map[uuid.UUID]*ent.Plan{}
	for _, p := range ps {
		plans[p.Id] = p
		if p.Initial {
			initial = p
		}
	}

	wq := db.Workspace.Query().Where(entworkspace.TenantId(product), entworkspace.DateErasedIsNil())
	eq := db.WorkspaceEvent.Query().Where(
		entworkspaceevent.TenantId(product),
		entworkspaceevent.Kind(int32(levyan.WorkspaceEventKind_WORKSPACE_EVENT_KIND_DESTROYED)),
	)
	gq := db.Grant.Query().Where(
		entgrant.TenantId(product),
		entgrant.DateErasedIsNil(),
		entgrant.SourceNEQ(int32(levyan.GrantSource_GRANT_SOURCE_RULE)),
		entgrant.Or(entgrant.Renews(true), entgrant.DateExpiredGT(now)),
	)
	if r.only != nil {
		wq.Where(entworkspace.IdIn(r.only...))
		eq.Where(entworkspaceevent.WorkspaceIdIn(r.only...))
		gq.Where(entgrant.WorkspaceIdIn(r.only...))
	}
	ws, err := wq.Order(ent.Asc(entworkspace.FieldId)).All(ctx)
	if err != nil {
		return nil, err
	}
	es, err := eq.All(ctx)
	if err != nil {
		return nil, err
	}
	gs, err := gq.All(ctx)
	if err != nil {
		return nil, err
	}

	destroyed := map[uuid.UUID]bool{}
	for _, e := range es {
		destroyed[e.WorkspaceId] = true
	}
	type of struct {
		ws  uuid.UUID
		key string
	}
	hand := map[of][]*ent.Grant{}
	for _, g := range gs {
		if grants.ByHand(levyan.GrantSource(g.Source)) {
			k := of{g.WorkspaceId, g.Key}
			hand[k] = append(hand[k], g)
		}
	}

	var out []grants.Want
	for _, w := range ws {
		// One levyan first heard of since is one it did not know of at `now`,
		// which reconciliation asks of a while ago; a process whose clock is
		// a little behind is not that.
		if destroyed[w.Id] || w.DateCreated.After(now.Add(grants.Lag)) {
			continue
		}
		p := initial
		if v, ok := plans[w.PlanId]; ok {
			p = v
		}
		if p == nil {
			continue
		}
		for _, g := range p.Grants.GetGrants() {
			from, ever := after(hand[of{w.Id, g.GetKey()}], now)
			if !ever {
				continue
			}
			out = append(out, grants.Want{
				Workspace: w.Id, Key: g.GetKey(), Value: Value(g), From: from,
				Desc: "요금제 " + p.Alias,
			})
		}
	}

	return out, nil
}

// after is when nothing given by hand, of `gs`, is in force any longer, going
// on from `now`: zero when nothing is, and false when something renews, which
// has no end to go by.
func after(gs []*ent.Grant, now time.Time) (time.Time, bool) {
	slices.SortFunc(gs, func(a, b *ent.Grant) int { return a.DateEffective.Compare(b.DateEffective) })
	at := now
	for _, g := range gs {
		if g.DateEffective.After(at) {
			break
		}
		if g.Renews {
			return time.Time{}, false
		}
		if g.DateExpired.After(at) {
			at = g.DateExpired
		}
	}
	if !at.After(now) {
		return time.Time{}, true
	}

	return grants.Moment(at), true
}

// Value is what a plan's grant gives, as payday's `entitle` reads it.
func Value(g *levyan.PlanGrant) entitle.Value {
	switch g.WhichGives() {
	case levyan.PlanGrant_On_case:
		return entitle.On
	case levyan.PlanGrant_Limit_case:
		return entitle.Limited(g.GetLimit())
	case levyan.PlanGrant_Unlimited_case:
		return entitle.Unlimited
	}

	return entitle.None
}
