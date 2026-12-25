package admin_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	levyanv1 "github.com/lesomnus/levyan/api/levyan/v1"
	"github.com/lesomnus/levyan/internal/levyantest"
	"github.com/lesomnus/levyan/server/admin"
)

// An operator makes a plan up, changes it, assigns it and takes it back, and
// erases it: each write on the trail as theirs, the grants that follow
// included.
func TestAnOperatorMakesUpPlans(t *testing.T) {
	x := require.New(t)
	d := open(t, map[string]string{"alice": aliceKey})
	flux := d.w.Product("flux")
	key, _ := d.w.Key(flux, "flux-prod", nil)
	ws := levyantest.Tenant().String()
	_, err := levyanv1.NewWorkspaceServiceClient(d.w.Serve()).Arrive(levyantest.As(t.Context(), key), levyanv1.ArriveRequest_builder{Workspace: ws}.Build())
	x.NoError(err)

	const root = "/admin/products/flux/plans"
	var pro admin.Plan
	d.as(aliceKey, http.MethodPost, root, map[string]any{
		"alias": "pro", "name": "프로", "desc": "큰 팀", "grants": []map[string]any{
			{"key": "flux.files", "value": "on"}, {"key": "flux.quota.events", "value": "limit", "limit": 100000}, {"key": "flux.quota.boards", "value": "unlimited"},
		},
	}, &pro)
	x.Equal("프로", pro.Name)
	x.Len(pro.Grants, 3)
	x.Equal(int64(100000), *pro.Grants[1].Limit)
	x.False(pro.Initial)
	x.Equal(d.operator("alice"), d.actorOf(pro.Id))

	for what, g := range map[string]map[string]any{
		"restricts":         {"key": "flux.restricted", "value": "on"},
		"a limit of none":   {"key": "flux.x", "value": "limit"},
		"a switch of some":  {"key": "flux.x", "value": "on", "limit": 1},
		"a word of nothing": {"key": "flux.x", "value": "off"},
	} {
		code, b := d.ask(aliceKey, http.MethodPost, root, map[string]any{"alias": "bad", "grants": []map[string]any{g}})
		x.Equal(http.StatusBadRequest, code, "%s: %s", what, b)
	}
	code, b := d.ask(aliceKey, http.MethodPost, root, map[string]any{"alias": "pro"})
	x.Equal(http.StatusConflict, code, "%s", b)
	code, b = d.ask(aliceKey, http.MethodPost, root, map[string]any{"name": "nameless"})
	x.Equal(http.StatusBadRequest, code, "%s", b)

	var on admin.Assignment
	d.as(aliceKey, http.MethodPost, "/admin/products/flux/assignments", map[string]any{"workspace": ws, "plan": "pro"}, &on)
	x.Equal(admin.Assignment{Workspace: ws, Plan: "pro"}, on)
	var gs []admin.Grant
	d.as(aliceKey, http.MethodGet, "/admin/products/flux/grants?workspace="+ws, nil, &gs)
	x.Len(gs, 3)
	for _, g := range gs {
		x.Equal("rule", g.Source)
		x.Equal("plans", g.Rule)
		x.Equal(d.operator("alice"), d.actorOf(g.Id))
	}

	d.as(aliceKey, http.MethodPost, root+"/pro", map[string]any{
		"grants": []map[string]any{{"key": "flux.quota.events", "value": "limit", "limit": 5}}, "drop": []string{"flux.files"}, "initial": true,
	}, &pro)
	x.Equal("프로", pro.Name, "what is not said stays")
	x.Len(pro.Grants, 2)
	x.Equal(int64(5), *pro.Grants[0].Limit)
	x.True(pro.Initial)
	x.Equal(1, pro.Assigned)

	d.as(aliceKey, http.MethodGet, root+"/pro", nil, &pro)
	x.Equal([]string{ws}, pro.Workspaces)
	d.as(aliceKey, http.MethodPost, "/admin/products/flux/assignments", map[string]any{"workspace": ws}, &on)
	x.Equal(admin.Assignment{Workspace: ws, Plan: "pro", Initial: true}, on, "on it for being assigned none")

	code, b = d.ask(aliceKey, http.MethodPost, root+"/pro/erase", map[string]any{})
	x.Equal(http.StatusConflict, code, "%s", b)
	d.as(aliceKey, http.MethodPost, root+"/pro", map[string]any{"initial": false}, nil)
	d.as(aliceKey, http.MethodPost, root+"/pro/erase", map[string]any{}, nil)
	var ps []admin.Plan
	d.as(aliceKey, http.MethodGet, root, nil, &ps)
	x.Empty(ps)
	code, _ = d.ask(aliceKey, http.MethodGet, root+"/pro", nil)
	x.Equal(http.StatusNotFound, code)
}
