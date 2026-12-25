package admin

import (
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/lesomnus/payday/entitle"
	"github.com/lesomnus/payday/pdid"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/internal/ent"
	entplan "github.com/lesomnus/levyan/internal/ent/plan"
	entworkspace "github.com/lesomnus/levyan/internal/ent/workspace"
	"github.com/lesomnus/levyan/server/ledger"
	"github.com/lesomnus/levyan/server/plans"
)

// Plan is a named set of what a product's workspaces are granted.
type Plan struct {
	Id     string      `json:"id"`
	Alias  string      `json:"alias"`
	Name   string      `json:"name,omitempty"`
	Desc   string      `json:"desc,omitempty"`
	Grants []PlanGrant `json:"grants"`

	// Initial is the plan of every workspace assigned none.
	Initial bool `json:"initial,omitempty"`

	// Assigned is how many workspaces are assigned it, which those on it for
	// being assigned none are not of, and Workspaces the first of them, by
	// the identifiers of their payday tenants, when one plan is asked about.
	Assigned   int      `json:"assigned"`
	Workspaces []string `json:"workspaces,omitempty"`

	DateCreated time.Time `json:"date_created"`
	DateUpdated time.Time `json:"date_updated"`
}

// PlanGrant is one key of a plan's: on, limit or unlimited, and how much for a
// limit, as a grant's are.
type PlanGrant struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Limit *int64 `json:"limit,omitempty"`
}

// planned is `vs` as a plan keeps them; a word there is none of is left for
// the plan's own rule to refuse.
func planned(vs []PlanGrant) []*levyan.PlanGrant {
	out := []*levyan.PlanGrant{}
	for _, v := range vs {
		g := &levyan.PlanGrant{}
		g.SetKey(strings.TrimSpace(v.Key))
		switch {
		case v.Value == "on" && v.Limit == nil:
			g.SetOn(true)
		case v.Value == "unlimited" && v.Limit == nil:
			g.SetUnlimited(true)
		case v.Value == "limit" && v.Limit != nil:
			g.SetLimit(*v.Limit)
		}
		out = append(out, g)
	}

	return out
}

func planOf(v *ent.Plan, assigned int) Plan {
	out := Plan{
		Id: pdid.Id(v.Id).String(), Alias: v.Alias, Name: v.Name, Desc: v.Desc, Grants: []PlanGrant{},
		Initial: v.Initial, Assigned: assigned, DateCreated: v.DateCreated.UTC(), DateUpdated: v.DateUpdated.UTC(),
	}
	for _, g := range v.Grants.GetGrants() {
		p := PlanGrant{Key: g.GetKey()}
		switch u := plans.Value(g); u.Kind() {
		case entitle.KindOn:
			p.Value = "on"
		case entitle.KindUnlimited:
			p.Value = "unlimited"
		default:
			n := g.GetLimit()
			p.Value, p.Limit = "limit", &n
		}
		out.Grants = append(out.Grants, p)
	}

	return out
}

// assigned is how many workspaces of product `t` are assigned plan `id`.
func (a *Routes) assigned(r *http.Request, t *ent.Tenant, id uuid.UUID) (int, error) {
	return a.S.Ent.Workspace.Query().Where(entworkspace.TenantId(t.Id), entworkspace.PlanId(id)).Count(r.Context())
}

func (a *Routes) plans(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	vs, err := a.S.Ent.Plan.Query().
		Where(entplan.TenantId(t.Id), entplan.DateErasedIsNil()).
		Order(ent.Asc(entplan.FieldDateCreated), ent.Asc(entplan.FieldId)).
		All(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	out := []Plan{}
	for _, v := range vs {
		n, err := a.assigned(r, t, v.Id)
		if err != nil {
			fail(w, r, err)
			return
		}
		out = append(out, planOf(v, n))
	}

	answer(w, http.StatusOK, out)
}

func (a *Routes) plan(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	a.answerPlan(w, r, t, http.StatusOK, r.PathValue("plan"))
}

// answerPlan answers with plan `alias` of `t`, and the first of the workspaces
// assigned it.
func (a *Routes) answerPlan(w http.ResponseWriter, r *http.Request, t *ent.Tenant, code int, alias string) {
	v, err := plans.Find(r.Context(), a.S.Ent, pdid.Id(t.Id), alias)
	if err != nil {
		fail(w, r, err)
		return
	}
	n, err := a.assigned(r, t, v.Id)
	if err != nil {
		fail(w, r, err)
		return
	}
	ws, err := a.S.Ent.Workspace.Query().
		Where(entworkspace.TenantId(t.Id), entworkspace.PlanId(v.Id)).
		Order(ent.Asc(entworkspace.FieldDateCreated), ent.Asc(entworkspace.FieldId)).
		Limit(500).
		All(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	out := planOf(v, n)
	for _, w := range ws {
		out.Workspaces = append(out.Workspaces, text(w.Key))
	}

	answer(w, code, out)
}

// addPlan makes up a plan of a product, as the operator.
func (a *Routes) addPlan(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	var in struct {
		Alias   string      `json:"alias"`
		Name    string      `json:"name"`
		Desc    string      `json:"desc"`
		Grants  []PlanGrant `json:"grants"`
		Initial bool        `json:"initial"`
	}
	if !read(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Alias) == "" {
		http.Error(w, "a plan is made up under an alias: pro", http.StatusBadRequest)
		return
	}

	v, err := a.S.Plans.Add(r.Context(), pdid.Id(t.Id), levyan.Plan_builder{
		Alias: strings.TrimSpace(in.Alias), Name: strings.TrimSpace(in.Name), Desc: strings.TrimSpace(in.Desc),
		Grants: levyan.PlanGrants_builder{Grants: planned(in.Grants)}.Build(), Initial: in.Initial,
	}.Build())
	if err != nil {
		fail(w, r, err)
		return
	}
	a.answerPlan(w, r, t, http.StatusCreated, v.GetAlias())
}

// setPlan changes a plan for every workspace on it, as the operator: what the
// request leaves out stays.
func (a *Routes) setPlan(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	var in struct {
		Name    *string     `json:"name"`
		Desc    *string     `json:"desc"`
		Grants  []PlanGrant `json:"grants"`
		Drop    []string    `json:"drop"`
		Initial *bool       `json:"initial"`
	}
	if !read(w, r, &in) {
		return
	}

	v, err := a.S.Plans.Set(r.Context(), pdid.Id(t.Id), r.PathValue("plan"), plans.Change{
		Name: in.Name, Desc: in.Desc, Gives: planned(in.Grants), Drops: in.Drop, Initial: in.Initial,
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	a.answerPlan(w, r, t, http.StatusOK, v.GetAlias())
}

func (a *Routes) erasePlan(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	if err := a.S.Plans.Erase(r.Context(), pdid.Id(t.Id), r.PathValue("plan")); err != nil {
		fail(w, r, err)
		return
	}

	answer(w, http.StatusOK, map[string]string{"alias": r.PathValue("plan")})
}

// Assignment is the plan a workspace is on.
type Assignment struct {
	Workspace string `json:"workspace"`

	// Plan is its plan by its alias, empty for none, and Initial whether it is
	// on it for being assigned none.
	Plan    string `json:"plan"`
	Initial bool   `json:"initial,omitempty"`
}

// assignPlan assigns a workspace a plan, as the operator, or none of its own
// when the request names none.
func (a *Routes) assignPlan(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	var in struct {
		Workspace string `json:"workspace"`
		Plan      string `json:"plan"`
	}
	if !read(w, r, &in) {
		return
	}
	key, err := ledger.Workspace(strings.TrimSpace(in.Workspace))
	if err != nil {
		http.Error(w, "workspace: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := a.S.Plans.Assign(r.Context(), pdid.Id(t.Id), key, in.Plan); err != nil {
		fail(w, r, err)
		return
	}

	ws, err := a.S.Ent.Workspace.Query().Where(entworkspace.TenantId(t.Id), entworkspace.Key(key.Bytes())).Only(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	v, err := plans.Of(r.Context(), a.S.Ent, ws)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := Assignment{Workspace: key.String()}
	if v != nil {
		out.Plan, out.Initial = v.Alias, ws.PlanId == (uuid.UUID{})
	}

	answer(w, http.StatusOK, out)
}
