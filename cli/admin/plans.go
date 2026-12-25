package admincli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/arg"
	"github.com/lesomnus/xli/flg"

	"github.com/lesomnus/levyan/server/admin"
)

func printPlan(self *xli.Command, v admin.Plan) {
	gives := []string{}
	for _, g := range v.Grants {
		value := g.Value
		if g.Limit != nil {
			value = strconv.FormatInt(*g.Limit, 10)
		}
		gives = append(gives, g.Key+" "+value)
	}
	if len(gives) == 0 {
		gives = append(gives, "nothing")
	}
	initial := ""
	if v.Initial {
		initial = "initial, "
	}
	self.Printf("%s\t%s\t%s\t%s%d assigned\t%s\n", v.Id, v.Alias, v.Name, initial, v.Assigned, strings.Join(gives, ", "))
}

func printAssignment(self *xli.Command, v admin.Assignment) {
	switch {
	case v.Plan == "":
		self.Printf("%s\ton no plan\n", v.Workspace)
	case v.Initial:
		self.Printf("%s\ton %s\tthe initial one\n", v.Workspace, v.Plan)
	default:
		self.Printf("%s\ton %s\n", v.Workspace, v.Plan)
	}
}

// gives are the flags that say what a plan grants, each as many times as it
// has keys of it.
func gives() flg.Flags {
	return flg.Flags{
		&flg.Strings{Name: "on", Brief: "a feature, on: flux.files; again for another"},
		&flg.Strings{Name: "limit", Brief: "how much may be held, KEY=N: the whole of it, never an amount to add; again for another"},
		&flg.Strings{Name: "unlimited", Brief: "a key with no bound at all; again for another"},
	}
}

func givesOf(self *xli.Command) ([]admin.PlanGrant, error) {
	out := []admin.PlanGrant{}
	for _, name := range []string{"on", "unlimited"} {
		vs, _ := flg.Find[[]string](self, name)
		for _, v := range vs {
			out = append(out, admin.PlanGrant{Key: strings.TrimSpace(v), Value: name})
		}
	}
	vs, _ := flg.Find[[]string](self, "limit")
	for _, v := range vs {
		k, n, ok := strings.Cut(v, "=")
		if !ok {
			return nil, fmt.Errorf("--limit: %q is not KEY=N", v)
		}
		limit, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("--limit: %q: %w", v, err)
		}
		out = append(out, admin.PlanGrant{Key: strings.TrimSpace(k), Value: "limit", Limit: &limit})
	}

	return out, nil
}

func newCmdPlan() *xli.Command {
	planArg := &arg.String{Name: "PLAN", Brief: "by its alias: pro"}
	plans := func(self *xli.Command) string {
		return "/admin/products/" + url.PathEscape(argOf(self, "PRODUCT")) + "/plans"
	}
	one := func(self *xli.Command) string { return plans(self) + "/" + url.PathEscape(argOf(self, "PLAN")) }
	assign := func(ctx context.Context, self *xli.Command, plan string) error {
		c, err := clientOf(self)
		if err != nil {
			return err
		}
		var v admin.Assignment
		if err := c.do(ctx, http.MethodPost, "/admin/products/"+url.PathEscape(argOf(self, "PRODUCT"))+"/assignments", map[string]any{
			"workspace": str(self, "workspace"), "plan": plan,
		}, &v); err != nil {
			return err
		}
		printAssignment(self, v)
		return nil
	}

	return &xli.Command{
		Name:  "plan",
		Brief: "what a product's workspaces are granted by the name of: make plans up, change them, assign them",
		Commands: xli.Commands{
			{
				Name:  "add",
				Brief: "make up a plan: a name, and the grants of every workspace on it",
				Flags: append(gives(),
					&flg.String{Name: "name", Brief: "what a person calls it: 프로"},
					&flg.String{Name: "desc", Brief: "what it is for"},
					&flg.Switch{Name: "initial", Brief: "the plan of every workspace assigned none, in place of the one that is"},
					&flg.Switch{Name: "yes", Brief: "do it"},
				),
				Args: arg.Args{productArg, planArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					if err := yes(self, "plan add"); err != nil {
						return err
					}
					c, err := clientOf(self)
					if err != nil {
						return err
					}
					gs, err := givesOf(self)
					if err != nil {
						return err
					}
					initial, _ := flg.Find[bool](self, "initial")
					var v admin.Plan
					if err := c.do(ctx, http.MethodPost, plans(self), map[string]any{
						"alias": argOf(self, "PLAN"), "name": str(self, "name"), "desc": str(self, "desc"), "grants": gs, "initial": initial,
					}, &v); err != nil {
						return err
					}
					printPlan(self, v)
					return next(ctx)
				}),
			},
			{
				Name:  "set",
				Brief: "change a plan, at once and for every workspace on it: what no flag names stays as it is",
				Flags: append(gives(),
					&flg.Strings{Name: "drop", Brief: "a key it grants no longer; again for another"},
					&flg.String{Name: "name", Brief: "what a person calls it"},
					&flg.String{Name: "desc", Brief: "what it is for"},
					&flg.Switch{Name: "initial", Brief: "the plan of every workspace assigned none, in place of the one that is"},
					&flg.Switch{Name: "not-initial", Brief: "the initial plan no longer: a workspace assigned none is on none"},
					&flg.Switch{Name: "yes", Brief: "do it"},
				),
				Args: arg.Args{productArg, planArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					if err := yes(self, "plan set"); err != nil {
						return err
					}
					c, err := clientOf(self)
					if err != nil {
						return err
					}
					gs, err := givesOf(self)
					if err != nil {
						return err
					}
					drop, _ := flg.Find[[]string](self, "drop")
					body := map[string]any{"grants": gs, "drop": drop}
					for _, k := range []string{"name", "desc"} {
						if v, ok := flg.Find[string](self, k); ok {
							body[k] = strings.TrimSpace(v)
						}
					}
					initial, _ := flg.Find[bool](self, "initial")
					not, _ := flg.Find[bool](self, "not-initial")
					switch {
					case initial && not:
						return errors.New("plan set: one of --initial and --not-initial")
					case initial, not:
						body["initial"] = initial
					}
					var v admin.Plan
					if err := c.do(ctx, http.MethodPost, one(self), body, &v); err != nil {
						return err
					}
					printPlan(self, v)
					return next(ctx)
				}),
			},
			{
				Name:  "ls",
				Brief: "a product's plans, with what each grants",
				Args:  arg.Args{productArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					c, err := clientOf(self)
					if err != nil {
						return err
					}
					var vs []admin.Plan
					if err := c.do(ctx, http.MethodGet, plans(self), nil, &vs); err != nil {
						return err
					}
					for _, v := range vs {
						printPlan(self, v)
					}
					return next(ctx)
				}),
			},
			{
				Name:  "show",
				Brief: "one plan, and the workspaces assigned it",
				Args:  arg.Args{productArg, planArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					c, err := clientOf(self)
					if err != nil {
						return err
					}
					var v admin.Plan
					if err := c.do(ctx, http.MethodGet, one(self), nil, &v); err != nil {
						return err
					}
					printPlan(self, v)
					if v.Desc != "" {
						self.Printf("%s\n", v.Desc)
					}
					for _, w := range v.Workspaces {
						self.Printf("workspace\t%s\n", w)
					}
					if n := v.Assigned - len(v.Workspaces); n > 0 {
						self.Printf("and %d more\n", n)
					}
					return next(ctx)
				}),
			},
			{
				Name:  "erase",
				Brief: "erase a plan no workspace is assigned and that is not the initial one",
				Flags: flg.Flags{&flg.Switch{Name: "yes", Brief: "do it"}},
				Args:  arg.Args{productArg, planArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					if err := yes(self, "plan erase"); err != nil {
						return err
					}
					c, err := clientOf(self)
					if err != nil {
						return err
					}
					if err := c.do(ctx, http.MethodPost, one(self)+"/erase", map[string]string{}, nil); err != nil {
						return err
					}
					return next(ctx)
				}),
			},
			{
				Name:  "assign",
				Brief: "have a workspace on a plan from now, and granted what it says at once",
				Flags: flg.Flags{
					&flg.String{Name: "workspace", Brief: "the workspace, by the identifier of its payday tenant"},
					&flg.Switch{Name: "yes", Brief: "do it"},
				},
				Args: arg.Args{productArg, planArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					if err := yes(self, "plan assign"); err != nil {
						return err
					}
					plan := argOf(self, "PLAN")
					if plan == "" {
						return errors.New("plan assign: which plan, by its alias; `plan unassign` is none of its own")
					}
					if err := assign(ctx, self, plan); err != nil {
						return err
					}
					return next(ctx)
				}),
			},
			{
				Name:  "unassign",
				Brief: "have a workspace on no plan of its own from now: on the product's initial one, if it has one",
				Flags: flg.Flags{
					&flg.String{Name: "workspace", Brief: "the workspace, by the identifier of its payday tenant"},
					&flg.Switch{Name: "yes", Brief: "do it"},
				},
				Args: arg.Args{productArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					if err := yes(self, "plan unassign"); err != nil {
						return err
					}
					if err := assign(ctx, self, ""); err != nil {
						return err
					}
					return next(ctx)
				}),
			},
		},
		Handler: xli.RequireSubcommand(),
	}
}
