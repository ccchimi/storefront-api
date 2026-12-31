package api

import (
	"net/http"

	"github.com/ccchimi/storefront-api/internal/money"
	"github.com/ccchimi/storefront-api/internal/wholesale"
)

func (a *API) ready(w http.ResponseWriter, r *http.Request) error {
	if err := a.svc.Ping(r.Context()); err != nil {
		return send(w, http.StatusServiceUnavailable, map[string]string{"status": "database unreachable"})
	}
	return send(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) login(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email, Password string }
	if _, err := read(r, &in); err != nil {
		return err
	}
	if in.Email == "" || len(in.Email) > 254 {
		return bad("email", "is required, up to 254 characters")
	}
	if in.Password == "" || len(in.Password) > 200 {
		return bad("password", "is required, up to 200 characters")
	}
	s, err := a.svc.Login(r.Context(), in.Email, in.Password)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return send(w, http.StatusCreated, s)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request, _ wholesale.Actor) error {
	token, err := bearer(r)
	if err != nil {
		return err
	}
	if err := a.svc.Logout(r.Context(), token); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) catalog(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	account, err := queryInt(r, "account_id", 0, 1<<62)
	if err != nil {
		return err
	}
	limit, err := queryInt(r, "limit", 25, 100)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	items, err := a.svc.Catalog(r.Context(), actor, account, q.Get("search"), q.Get("after"), int(limit))
	return list(w, items, err)
}

func (a *API) createOrder(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	var in struct {
		AccountID int64                `json:"account_id"`
		Reference string               `json:"reference"`
		Lines     []wholesale.Quantity `json:"lines"`
	}
	req, err := read(r, &in)
	if err != nil {
		return err
	}
	res, err := a.svc.CreateOrder(r.Context(), actor, req, in.AccountID, in.Reference, in.Lines)
	return reply(w, res, err)
}

func (a *API) listOrders(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	before, limit, err := page(r)
	if err != nil {
		return err
	}
	orders, err := a.svc.Orders(r.Context(), actor, wholesale.Status(r.URL.Query().Get("status")), before, limit)
	return list(w, orders, err)
}

func (a *API) getOrder(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	o, err := a.svc.Order(r.Context(), actor, id)
	return result(w, o, err)
}

func (a *API) replaceLines(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Lines []wholesale.Quantity `json:"lines"`
	}
	if _, err := read(r, &in); err != nil {
		return err
	}
	o, err := a.svc.ReplaceLines(r.Context(), actor, id, in.Lines)
	return result(w, o, err)
}

func (a *API) submit(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		ExpectedTotal *money.Cents `json:"expected_total"`
	}
	if _, err := read(r, &in); err != nil {
		return err
	}
	o, err := a.svc.Submit(r.Context(), actor, id, in.ExpectedTotal)
	return result(w, o, err)
}

func (a *API) cancel(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	o, err := a.svc.Cancel(r.Context(), actor, id)
	return result(w, o, err)
}

func (a *API) closeOrder(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	o, err := a.svc.CloseOrder(r.Context(), actor, id)
	return result(w, o, err)
}

func (a *API) decide(approve bool) private {
	return func(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		var in struct{ Note string }
		if _, err := read(r, &in); err != nil {
			return err
		}
		o, err := a.svc.Decide(r.Context(), actor, id, approve, in.Note)
		return result(w, o, err)
	}
}

func (a *API) ship(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Lines []wholesale.Quantity `json:"lines"`
	}
	req, err := read(r, &in)
	if err != nil {
		return err
	}
	res, err := a.svc.Ship(r.Context(), actor, req, id, in.Lines)
	return reply(w, res, err)
}

func (a *API) takeBack(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Reason  string               `json:"reason"`
		Restock *bool                `json:"restock"`
		Lines   []wholesale.Quantity `json:"lines"`
	}
	req, err := read(r, &in)
	if err != nil {
		return err
	}
	if in.Restock == nil {
		return bad("restock", "is required: true if the goods can be sold again")
	}
	res, err := a.svc.Return(r.Context(), actor, req, id, in.Reason, *in.Restock, in.Lines)
	return reply(w, res, err)
}

func (a *API) listAccounts(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	accounts, err := a.svc.Accounts(r.Context(), actor)
	return list(w, accounts, err)
}

func (a *API) createAccount(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	var in wholesale.NewAccount
	if _, err := read(r, &in); err != nil {
		return err
	}
	acc, err := a.svc.CreateAccount(r.Context(), actor, in)
	if err != nil {
		return err
	}
	return send(w, http.StatusCreated, acc)
}

func (a *API) getAccount(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	acc, err := a.svc.Account(r.Context(), actor, id)
	return result(w, acc, err)
}

func (a *API) setCredit(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		CreditLimit *money.Cents `json:"credit_limit"`
		Suspended   *bool        `json:"suspended"`
	}
	if _, err := read(r, &in); err != nil {
		return err
	}
	if in.CreditLimit == nil || in.Suspended == nil {
		return bad("body", "credit_limit and suspended are both required")
	}
	acc, err := a.svc.SetCredit(r.Context(), actor, id, *in.CreditLimit, *in.Suspended)
	return result(w, acc, err)
}

func (a *API) statement(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	before, limit, err := page(r)
	if err != nil {
		return err
	}
	entries, err := a.svc.Statement(r.Context(), actor, id, before, limit)
	return list(w, entries, err)
}

func (a *API) pay(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		Amount money.Cents `json:"amount"`
		Detail string      `json:"detail"`
	}
	req, err := read(r, &in)
	if err != nil {
		return err
	}
	res, err := a.svc.RecordPayment(r.Context(), actor, req, id, in.Amount, in.Detail)
	return reply(w, res, err)
}

func (a *API) stock(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	stock, err := a.svc.Stock(r.Context(), actor)
	return list(w, stock, err)
}

func (a *API) receive(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	var in struct {
		Detail string               `json:"detail"`
		Lines  []wholesale.Quantity `json:"lines"`
	}
	req, err := read(r, &in)
	if err != nil {
		return err
	}
	res, err := a.svc.Receive(r.Context(), actor, req, in.Detail, in.Lines)
	return reply(w, res, err)
}

func (a *API) setPrice(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	var in struct {
		Price money.Cents `json:"price"`
	}
	if _, err := read(r, &in); err != nil {
		return err
	}
	if err := a.svc.SetNegotiatedPrice(r.Context(), actor, r.PathValue("code"), r.PathValue("sku"), in.Price); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) createUser(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error {
	var in wholesale.NewUser
	if _, err := read(r, &in); err != nil {
		return err
	}
	u, err := a.svc.CreateUser(r.Context(), actor, in)
	if err != nil {
		return err
	}
	return send(w, http.StatusCreated, u)
}
