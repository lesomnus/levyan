package plans

import (
	"context"

	"github.com/lesomnus/payday/entitle"
	"github.com/lesomnus/payday/pderr"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/server/bare"
	"github.com/lesomnus/levyan/server/grants"
	"github.com/lesomnus/levyan/server/payers"
)

// Layer is what a plan may be, said of every write of one, on both stacks
// (`cmd.Build`): an operator's alone, granting each key once and something --
// on, a limit or no bound -- and never a key the product is restricted by,
// which a plan would hold every workspace on it by. And a workspace's plan is
// an operator's to say, and one of the workspace's own product.
type Layer struct{ levyan.Overlay }

// Build makes a builder of this layer so that it can be stacked.
func Build() levyan.Builder { return builder{} }

type builder struct{}

func (builder) Build(next levyan.Server) (levyan.Server, error) {
	return Layer{levyan.NewOverlay(next)}, nil
}

// WithDriver is this layer over the stack put on `drv`.
func (s Layer) WithDriver(drv dialect.Driver) (levyan.Server, error) {
	next, err := enttx.Rebind(s.Next(), drv)
	if err != nil {
		return nil, err
	}

	return Layer{levyan.NewOverlay(next)}, nil
}

var (
	_ levyan.Server               = Layer{}
	_ enttx.Binder[levyan.Server] = Layer{}
)

type layerPlan struct {
	Layer
	levyan.PlanServiceServer
}

func (s Layer) Plan() levyan.PlanServiceServer {
	v := layerPlan{s, s.Next().Plan()}
	v.PlanServiceServer = bare.PlanWithAddRule(v.PlanServiceServer, v.admit)
	return v
}

func (s layerPlan) admit(ctx context.Context, req *levyan.PlanAddRequest) (*levyan.PlanAddRequest, error) {
	if err := operator(ctx); err != nil {
		return nil, err
	}
	if err := s.check(ctx, req.GetTenant(), req.GetGrants()); err != nil {
		return nil, err
	}

	return req, nil
}

func (s layerPlan) Patch(ctx context.Context, req *levyan.PlanPatchRequest) (*levyan.Plan, error) {
	if err := operator(ctx); err != nil {
		return nil, err
	}
	if req.HasGrants() {
		was, err := s.Next().Plan().Get(ctx, levyan.PlanGetRequest_builder{
			Ref:    req.GetRef(),
			Select: levyan.PlanSelect_builder{Tenant: levyan.TenantSelect_builder{Alias: proto.Bool(true)}.Build()}.Build(),
		}.Build())
		if err != nil {
			return nil, err
		}
		if err := s.check(ctx, levyan.TenantRef_builder{Id: was.GetTenant().GetId()}.Build(), req.GetGrants()); err != nil {
			return nil, err
		}
	}

	return s.PlanServiceServer.Patch(ctx, req)
}

func (s layerPlan) Erase(ctx context.Context, req *levyan.PlanRef) (*levyan.PlanEraseResponse, error) {
	if err := operator(ctx); err != nil {
		return nil, err
	}

	return s.PlanServiceServer.Erase(ctx, req)
}

// check is what a plan of product `ref` may grant.
func (s Layer) check(ctx context.Context, ref *levyan.TenantRef, v *levyan.PlanGrants) error {
	if len(v.GetGrants()) == 0 {
		return nil
	}
	t, err := s.Next().Tenant().Get(ctx, levyan.TenantGetRequest_builder{
		Ref:    ref,
		Select: levyan.TenantSelect_builder{Alias: proto.Bool(true)}.Build(),
	}.Build())
	if err != nil {
		return err
	}
	reserved := map[string]bool{}
	for _, f := range []func(string) (string, error){grants.Restricted, grants.Readonly} {
		// A product whose alias makes no key has none to keep.
		if k, err := f(t.GetAlias()); err == nil {
			reserved[k] = true
		}
	}

	seen := map[string]bool{}
	for _, g := range v.GetGrants() {
		k := g.GetKey()
		switch err := entitle.CheckKey(k); {
		case err != nil:
			return pderr.Invalidf("grants", "%s", err)
		case reserved[k]:
			return pderr.Invalidf("grants", "%s restricts a workspace, which billing says and no plan", k)
		case seen[k]:
			return pderr.Invalidf("grants", "%s is granted twice", k)
		}
		seen[k] = true

		switch g.WhichGives() {
		case levyan.PlanGrant_On_case:
			if !g.GetOn() {
				return pderr.Invalidf("grants", "%s: what a plan does not grant it leaves out", k)
			}
		case levyan.PlanGrant_Unlimited_case:
			if !g.GetUnlimited() {
				return pderr.Invalidf("grants", "%s: what a plan does not grant it leaves out", k)
			}
		case levyan.PlanGrant_Limit_case:
			if g.GetLimit() < 0 {
				return pderr.Invalidf("grants", "%s: a limit is zero or more, and not %d", k, g.GetLimit())
			}
		default:
			return pderr.Invalidf("grants", "%s: a feature on, a limit, or no bound", k)
		}
	}

	return nil
}

type layerWorkspace struct {
	Layer
	levyan.WorkspaceServiceServer
}

func (s Layer) Workspace() levyan.WorkspaceServiceServer {
	v := layerWorkspace{s, s.Next().Workspace()}
	v.WorkspaceServiceServer = bare.WorkspaceWithAddRule(v.WorkspaceServiceServer, v.admit)
	return v
}

func (layerWorkspace) admit(ctx context.Context, req *levyan.WorkspaceAddRequest) (*levyan.WorkspaceAddRequest, error) {
	if req.HasPlan() {
		return nil, pderr.Invalidf("plan", "a workspace is assigned a plan once it is in, by a Patch")
	}

	return req, nil
}

func (s layerWorkspace) Patch(ctx context.Context, req *levyan.WorkspacePatchRequest) (*levyan.Workspace, error) {
	if !req.HasPlan() && !req.GetPlanNull() {
		return s.WorkspaceServiceServer.Patch(ctx, req)
	}
	if err := operator(ctx); err != nil {
		return nil, err
	}
	if req.HasPlan() {
		tenant := levyan.TenantSelect_builder{Alias: proto.Bool(true)}.Build()
		w, err := s.Next().Workspace().Get(ctx, levyan.WorkspaceGetRequest_builder{Ref: req.GetRef(), Select: levyan.WorkspaceSelect_builder{Tenant: tenant}.Build()}.Build())
		if err != nil {
			return nil, err
		}
		p, err := s.Next().Plan().Get(ctx, levyan.PlanGetRequest_builder{Ref: req.GetPlan(), Select: levyan.PlanSelect_builder{Tenant: tenant}.Build()}.Build())
		if err != nil {
			return nil, err
		}
		if string(w.GetTenant().GetId()) != string(p.GetTenant().GetId()) {
			return nil, pderr.Invalidf("plan", "a workspace's plan is one of its own product's")
		}
	}

	return s.WorkspaceServiceServer.Patch(ctx, req)
}

func operator(ctx context.Context) error {
	if !payers.Operator(ctx) {
		return status.Error(codes.PermissionDenied, "a plan, and which one a workspace is on, is an operator's to say")
	}

	return nil
}
