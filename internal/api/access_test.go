package api

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ccchimi/storefront-api/internal/wholesale"
)

func TestIdempotency(t *testing.T) {
	e := setup(t)
	id := e.submitted(ceibo, "approved", "YER-1000", 5).id()
	token := e.token(depot)
	one := body{"lines": lines("YER-1000", 1)}

	got := parallel(8, func(int) int { return e.send(token, "same-key-1", "POST", order(id, "shipments"), one).status })
	eq(t, "every retry succeeds", got[201], 8)
	eq(t, "shipped once", e.number(`SELECT count(*) FROM shipments`), 1)

	r := e.send(token, "same-key-1", "POST", order(id, "shipments"), one)
	eq(t, "replay header", r.header.Get("Idempotent-Replayed"), "true")
	r = e.send(token, "same-key-1", "POST", order(id, "shipments"), body{"lines": lines("YER-1000", 2)})
	eq(t, "different request", r.code(), "key_reused")
	eq(t, "missing key", e.send(token, "", "POST", order(id, "shipments"), one).status, 400)

	bad := body{"lines": lines("YER-1000", 99)}
	eq(t, "a failure", e.send(token, "same-key-2", "POST", order(id, "shipments"), bad).status, 400)
	eq(t, "doesn't use up the key", e.send(token, "same-key-2", "POST", order(id, "shipments"), one).status, 201)
}

func TestAccountsAreIsolated(t *testing.T) {
	e := setup(t)
	id := e.draft(ceibo, "YER-1000", 1)
	other := itoa(int(e.account(ceibo)["id"].(float64)))
	for _, tc := range [][2]string{
		{"GET", order(id, "")}, {"POST", order(id, "submit")}, {"POST", order(id, "cancel")},
		{"GET", "/v2/accounts/" + other}, {"GET", "/v2/accounts/" + other + "/statement"}, {"GET", "/v2/catalog?account_id=" + other},
	} {
		if r := e.do(rosa, tc[0], tc[1], body{}); r.status != 404 {
			t.Errorf("%s %s answered %d to another customer", tc[0], tc[1], r.status)
		}
	}
	r := e.do(rosa, "PUT", order(id, "lines"), body{"lines": lines("YER-1000", 9)})
	eq(t, "editing", r.status, 404)
	eq(t, "list", len(e.must(200, rosa, "GET", "/v2/orders", nil).items()), 0)
	r = e.do(rosa, "POST", "/v2/orders", body{"account_id": 1, "lines": lines("YER-1000", 1)})
	eq(t, "ordering for someone else", r.status, 404)
}

func TestRoles(t *testing.T) {
	e := setup(t)
	id := e.submitted(rosa, "pending_approval", "YER-1000", 6).id()
	some := body{"lines": lines("YER-1000", 1), "detail": "x"}
	for _, tc := range []struct {
		as, method, path string
		in               any
	}{
		{rosa, "POST", order(id, "approve"), body{"note": "me"}},
		{depot, "POST", order(id, "approve"), body{"note": "me"}},
		{sales, "POST", order(id, "shipments"), body{"lines": lines("YER-1000", 1)}},
		{depot, "POST", order(id, "cancel"), nil},
		{depot, "POST", "/v2/orders", body{"account_id": 1, "lines": lines("YER-1000", 1)}},
		{rosa, "POST", "/v2/stock/receipts", some},
		{sales, "POST", "/v2/stock/receipts", some},
		{rosa, "GET", "/v2/stock", nil},
		{rosa, "GET", "/v2/accounts", nil},
		{rosa, "POST", "/v2/accounts/2/payments", body{"amount": "1", "detail": "x"}},
		{sales, "PUT", "/v2/accounts/2/credit", body{"credit_limit": "1", "suspended": false}},
		{sales, "PUT", "/v2/price-lists/general/prices/YER-1000", body{"price": "1"}},
		{sales, "POST", "/v2/users", body{}},
	} {
		if r := e.do(tc.as, tc.method, tc.path, tc.in); r.status != 403 {
			t.Errorf("%s: %s %s answered %d %v", tc.as, tc.method, tc.path, r.status, r.body)
		}
	}
	for _, r := range New(e.svc, nil, discard{}).routes() {
		method, path, _ := strings.Cut(r.pattern, " ")
		if !strings.HasPrefix(path, "/v2/") || r.pattern == "POST /v2/sessions" {
			continue
		}
		path = strings.NewReplacer("{id}", "1", "{code}", "x", "{sku}", "x").Replace(path)
		if got := e.send("", "", method, path, nil).status; got != 401 {
			t.Errorf("%s answered %d without a token", r.pattern, got)
		}
	}
}

func TestSessions(t *testing.T) {
	e := setup(t)
	token := e.token(ceibo)
	eq(t, "valid", e.send(token, "", "GET", "/v2/me", nil).status, 200)
	eq(t, "logout", e.send(token, "", "DELETE", "/v2/sessions/current", nil).status, 204)
	eq(t, "after logout", e.send(token, "", "GET", "/v2/me", nil).status, 401)
	e.tokens.Clear()
	token = e.token(ceibo)
	e.advance(12 * time.Hour)
	eq(t, "after it expires", e.send(token, "", "GET", "/v2/me", nil).status, 401)
}

func TestLoginThrottling(t *testing.T) {
	e := setup(t)
	wrong := body{"email": ceibo, "password": "wrong"}
	got := parallel(20, func(int) int { return e.send("", "", "POST", "/v2/sessions", wrong).status })
	eq(t, "guesses that were checked, even in parallel", got[401], 8)
	eq(t, "the rest", got[429], 12)
	right := body{"email": strings.ToUpper(ceibo), "password": wholesale.DemoPassword}
	eq(t, "the right one has to wait too", e.send("", "", "POST", "/v2/sessions", right).status, 429)
	eq(t, "others aren't affected", e.must(200, rosa, "GET", "/v2/me", nil).status, 200)
	e.advance(11 * time.Minute)
	eq(t, "after the window", e.send("", "", "POST", "/v2/sessions", right).status, 201)
	eq(t, "unknown email", e.send("", "", "POST", "/v2/sessions", body{"email": "x@y.test", "password": "wrong"}).code(), "invalid_credentials")
}

func TestAdministration(t *testing.T) {
	e := setup(t)
	acc := body{"name": "Almacén Sur", "tax_id": "30-71111111-1", "price_list": "general", "payment_days": 15, "credit_limit": "50000"}
	id := e.must(201, admin, "POST", "/v2/accounts", acc).id()
	eq(t, "repeated CUIT", e.do(admin, "POST", "/v2/accounts", acc).code(), "tax_id_taken")
	acc["tax_id"] = "30-71111111-2"
	eq(t, "wrong check digit", e.do(admin, "POST", "/v2/accounts", acc).status, 400)

	user := body{"email": "Sur@Almacen.test", "name": "Leo", "password": wholesale.DemoPassword, "role": "buyer", "account_id": id}
	e.must(201, admin, "POST", "/v2/users", user)
	eq(t, "repeated email", e.do(admin, "POST", "/v2/users", user).code(), "email_taken")
	eq(t, "the new buyer sees their account", e.account("sur@almacen.test")["name"], "Almacén Sur")
	user["email"], user["role"] = "z@z.test", "sales"
	eq(t, "staff with an account", e.do(admin, "POST", "/v2/users", user).status, 400)
}

func TestCatalog(t *testing.T) {
	e := setup(t)
	price := func(as, sku string) any {
		return e.must(200, as, "GET", "/v2/catalog?search="+sku, nil).items()[0].(body)["unit_price"]
	}
	eq(t, "public price", price(rosa, "YER-1000"), "3800.00")
	eq(t, "list discount", price(ceibo, "YER-1000"), "3610.00")
	eq(t, "negotiated", price(litoral, "YER-1000"), "3250.00")
	eq(t, "wildcards are literal", len(e.must(200, rosa, "GET", "/v2/catalog?search=%25", nil).items()), 0)
	eq(t, "staff must choose an account", e.do(sales, "GET", "/v2/catalog", nil).status, 400)

	var seen []string
	for after := ""; ; {
		items := e.must(200, rosa, "GET", "/v2/catalog?limit=5&after="+after, nil).items()
		if len(items) == 0 {
			break
		}
		for _, i := range items {
			after = i.(body)["sku"].(string)
			seen = append(seen, after)
		}
	}
	eq(t, "every product, once", len(slices.Compact(seen)), 12)
}

func TestBadRequests(t *testing.T) {
	e := setup(t)
	for _, in := range []string{
		``, `[]`, `{`, `{} {}`, `null`, `{"lines":[]}`, `{"lines":[{"sku":"YER-1000","cases":0}]}`, `{"lines":[{"sku":"YER-1000","cases":1.5}]}`,
		`{"lines":[{"sku":"YER-1000","cases":"1"}]}`, `{"lines":[{"sku":"YER-1000","cases":10001}]}`, `{"lines":[{"sku":"NOPE","cases":1}]}`,
		`{"lines":[{"sku":"YER-1000","cases":1},{"sku":"YER-1000","cases":1}]}`, `{"lines":[{"sku":"YER-1000","cases":1}],"typo":1}`,
		`{"lines":[{"sku":"\u0000","cases":1}]}`,
	} {
		if r := e.do(ceibo, "POST", "/v2/orders", in); r.status != 400 || r.code() != "validation_failed" {
			t.Errorf("%s: %d %v", in, r.status, r.body)
		}
	}
	eq(t, "amount as a number", e.do(sales, "POST", "/v2/accounts/1/payments", `{"amount":10,"detail":"x"}`).status, 400)
	eq(t, "bad id", e.do(ceibo, "GET", "/v2/orders/abc", nil).status, 400)
	eq(t, "bad limit", e.do(ceibo, "GET", "/v2/orders?limit=1000", nil).status, 400)
	eq(t, "search with a null byte", e.do(ceibo, "GET", "/v2/catalog?search=%00", nil).status, 400)
	eq(t, "wrong method", e.do(ceibo, "DELETE", "/v2/orders", nil).status, 405)
}

func TestContractMatchesTheCode(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var documented, served []string
	for path, methods := range doc.Paths {
		for method := range methods {
			documented = append(documented, strings.ToUpper(method)+" "+path)
		}
	}
	for _, r := range New(nil, nil, discard{}).routes() {
		served = append(served, r.pattern)
	}
	slices.Sort(documented)
	slices.Sort(served)
	if !slices.Equal(documented, served) {
		t.Errorf("documented routes:\n%v\nserved:\n%v", documented, served)
	}
	for name, v := range map[string]any{
		"User": wholesale.Actor{}, "Session": wholesale.Session{}, "Item": wholesale.Item{}, "Order": wholesale.Order{}, "Line": wholesale.Line{},
		"OrderSummary": wholesale.OrderSummary{}, "Shipment": wholesale.Shipment{}, "Credit": wholesale.Credit{}, "Account": wholesale.Account{},
		"Entry": wholesale.Entry{}, "Stock": wholesale.Stock{}, "Quantity": wholesale.Quantity{}, "Problem": problem{},
	} {
		var fields, props []string
		for f := range reflect.TypeOf(v).Fields() {
			if tag, _, _ := strings.Cut(f.Tag.Get("json"), ","); tag != "" {
				fields = append(fields, tag)
			}
		}
		for p := range doc.Components.Schemas[name].Properties {
			props = append(props, p)
		}
		slices.Sort(fields)
		slices.Sort(props)
		if !slices.Equal(fields, props) {
			t.Errorf("%s: the code has %v and the contract %v", name, fields, props)
		}
	}
}
