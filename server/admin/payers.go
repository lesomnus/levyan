package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/lesomnus/payday/pdid"

	levyan "github.com/lesomnus/levyan"
	"github.com/lesomnus/levyan/internal/ent"
	"github.com/lesomnus/levyan/server/ledger"
)

// Payer is who pays for a workspace of a product, as an operator set them:
// the link in force from the latest, which may be the end of the period.
type Payer struct {
	Workspace string `json:"workspace"`

	// Account is the account at roster that pays, and BillingAccount what it
	// pays with, on the channel and in the currency that says.
	Account        string `json:"account"`
	BillingAccount string `json:"billing_account"`
	Channel        string `json:"channel"`
	Currency       string `json:"currency"`

	// Began is how the link began: set, or as it did when the billing account
	// was the one it was paid for with already.
	Began     string    `json:"began"`
	DateStart time.Time `json:"date_start"`

	// Until is when whoever pays now pays until, when it is another.
	Until *time.Time `json:"until,omitempty"`
}

// setPayer has a workspace paid for with a billing account, by the operator's
// hand: the first payer of a workspace nobody in particular made, or another
// from the end of the period. It is on the trail as theirs.
func (a *Routes) setPayer(w http.ResponseWriter, r *http.Request) {
	t, ok := a.product(w, r)
	if !ok {
		return
	}
	var in struct {
		Workspace      string `json:"workspace"`
		BillingAccount string `json:"billing_account"`
	}
	if !read(w, r, &in) {
		return
	}
	ws, err := ledger.Workspace(strings.TrimSpace(in.Workspace))
	if err != nil {
		http.Error(w, "workspace: "+err.Error(), http.StatusBadRequest)
		return
	}
	id, err := pdid.Parse(strings.TrimSpace(in.BillingAccount))
	if err != nil || id.IsZero() {
		http.Error(w, "billing_account: what the workspace is paid for with, by its identifier", http.StatusBadRequest)
		return
	}

	st, err := a.S.Payers.Set(r.Context(), pdid.Id(t.Id), ws, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	out, err := a.payerOf(r, ws, st.Current, st.Next)
	if err != nil {
		fail(w, r, err)
		return
	}

	answer(w, http.StatusOK, out)
}

func (a *Routes) payerOf(r *http.Request, ws pdid.Id, now, next *ent.Link) (Payer, error) {
	l := now
	if next != nil {
		l = next
	}
	ba, err := a.S.Ent.BillingAccount.Get(r.Context(), l.BillingAccountId)
	if err != nil {
		return Payer{}, err
	}
	out := Payer{
		Workspace: ws.String(), Account: pdid.Id(l.Payer).String(), BillingAccount: pdid.Id(ba.Id).String(),
		Channel: named(ba.Channel, "CHANNEL_"), Currency: ba.Currency,
		Began: named(levyan.LinkBegan(l.Began).String(), "LINK_BEGAN_"), DateStart: l.DateStart.UTC(),
	}
	if now != nil && next != nil && now.DateEnd != nil {
		until := now.DateEnd.UTC()
		out.Until = &until
	}

	return out, nil
}
