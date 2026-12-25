package admincli

import (
	"context"
	"net/http"
	"net/url"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/arg"
	"github.com/lesomnus/xli/flg"

	"github.com/lesomnus/levyan/server/admin"
)

func newCmdPayer() *xli.Command {
	return &xli.Command{
		Name:  "payer",
		Brief: "who pays for a product's workspaces: set one by hand",
		Commands: xli.Commands{
			{
				Name:  "set",
				Brief: "have a workspace paid for with a billing account: from the start of the period when nobody has paid for any of it, and from its end otherwise",
				Flags: flg.Flags{
					&flg.String{Name: "workspace", Brief: "the workspace, by the identifier of its payday tenant"},
					&flg.String{Name: "billing-account", Brief: "what it is paid for with, as `billing-account add` said it; whoever it is of pays"},
					&flg.Switch{Name: "yes", Brief: "do it"},
				},
				Args: arg.Args{productArg},
				Handler: xli.OnRun(func(ctx context.Context, self *xli.Command, next xli.Next) error {
					if err := yes(self, "payer set"); err != nil {
						return err
					}
					c, err := clientOf(self)
					if err != nil {
						return err
					}
					var v admin.Payer
					if err := c.do(ctx, http.MethodPost, "/admin/products/"+url.PathEscape(argOf(self, "PRODUCT"))+"/payers", map[string]any{
						"workspace": str(self, "workspace"), "billing_account": str(self, "billing-account"),
					}, &v); err != nil {
						return err
					}
					self.Printf("%s\t%s\t%s\t%s %s\tfrom %s", v.Workspace, v.Account, v.BillingAccount, v.Channel, v.Currency, when(v.DateStart))
					if v.Until != nil {
						self.Printf("\tanother until %s", when(*v.Until))
					}
					self.Printf("\n")
					return next(ctx)
				}),
			},
		},
		Handler: xli.RequireSubcommand(),
	}
}
