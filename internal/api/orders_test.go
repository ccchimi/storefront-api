package api

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOrderFromDraftToDelivery(t *testing.T) {
	e := setup(t)
	// 5% list discount, then 3% for ten cases: 3800.00 -> 3610.00 -> 3501.70 a unit.
	id := e.draft(ceibo, "YER-1000", 10, "ALF-0050", 2)
	eq(t, "a draft reserves nothing", e.free("YER-1000"), 400)

	o := e.must(200, ceibo, "POST", order(id, "submit"), body{"expected_total": "382090.00"}).body
	eq(t, "status", o["status"], "approved")
	yerba := o["lines"].([]any)[1].(body)
	eq(t, "unit price", yerba["unit_price"], "3501.70")
	eq(t, "discount", yerba["discount_bp"], 300.0)
	eq(t, "stock is reserved", e.free("YER-1000"), 390)
	eq(t, "committed", e.account(ceibo)["committed"], "382090.00")
	eq(t, "nothing is owed before delivery", e.account(ceibo)["balance"], "0.00")

	sh := e.must(201, depot, "POST", order(id, "shipments"), body{"lines": lines("YER-1000", 4)}).body
	eq(t, "charged only for what left", sh["amount"], "140068.00")
	eq(t, "status", sh["order_status"], "partially_shipped")
	acc := e.account(ceibo)
	eq(t, "balance", acc["balance"], "140068.00")
	eq(t, "committed", acc["committed"], "242022.00")
	eq(t, "available", acc["available"], "1117910.00")

	if r := e.do(depot, "POST", order(id, "shipments"), body{"lines": lines("YER-1000", 7)}); r.status != 400 {
		t.Errorf("shipped more than was left: %d %v", r.status, r.body)
	}
	if r := e.do(ceibo, "POST", order(id, "cancel"), nil); r.code() != "invalid_status" {
		t.Errorf("cancelled an order that was already shipping: %v", r.body)
	}

	e.must(200, sales, "POST", order(id, "close"), nil)
	eq(t, "closing frees the rest", e.free("YER-1000"), 396)
	eq(t, "nothing left committed", e.account(ceibo)["committed"], "0.00")

	c := e.must(201, depot, "POST", order(id, "returns"), body{"reason": "wet boxes", "restock": false, "lines": lines("YER-1000", 1)}).body
	eq(t, "credit at the price paid", c["amount"], "35017.00")
	eq(t, "damaged goods stay off the shelf", e.free("YER-1000"), 396)
	e.must(201, depot, "POST", order(id, "returns"), body{"reason": "wrong product", "restock": true, "lines": lines("YER-1000", 3)})
	eq(t, "good ones go back", e.free("YER-1000"), 399)
	eq(t, "balance", e.account(ceibo)["balance"], "0.00")
	if r := e.do(depot, "POST", order(id, "returns"), body{"reason": "again", "restock": true, "lines": lines("YER-1000", 1)}); r.status != 400 {
		t.Errorf("returned more than was shipped: %d", r.status)
	}
}

func TestPricesFreezeOnSubmit(t *testing.T) {
	e := setup(t)
	id := e.draft(litoral, "YER-1000", 1)
	e.must(204, admin, "PUT", "/v2/price-lists/cadenas/prices/YER-1000", body{"price": "4000"})

	r := e.do(litoral, "POST", order(id, "submit"), body{"expected_total": "32500.00"})
	eq(t, "a stale total is refused", r.code(), "price_changed")
	eq(t, "with the current one", r.body["details"].(body)["current"], "40000.00")
	eq(t, "and reserves nothing", e.free("YER-1000"), 400)

	e.must(200, litoral, "POST", order(id, "submit"), body{"expected_total": "40000.00"})
	e.must(204, admin, "PUT", "/v2/price-lists/cadenas/prices/YER-1000", body{"price": "9999"})
	eq(t, "a firm order keeps its price", e.must(200, litoral, "GET", order(id, ""), nil).body["total"], "40000.00")
}

func TestCreditHolds(t *testing.T) {
	e := setup(t)
	// Rosa's limit is 200,000.00; six cases of yerba are 228,000.00.
	held := e.submitted(rosa, "pending_approval", "YER-1000", 6)
	eq(t, "reason", held.body["holds"].([]any)[0], "over_credit_limit")
	eq(t, "held orders keep their stock", e.free("YER-1000"), 394)
	if r := e.do(depot, "POST", order(held.id(), "shipments"), body{"lines": lines("YER-1000", 1)}); r.code() != "invalid_status" {
		t.Errorf("shipped an order nobody approved: %v", r.body)
	}
	if r := e.do(sales, "POST", order(held.id(), "approve"), body{}); r.status != 400 {
		t.Errorf("approved without saying why: %d", r.status)
	}
	e.must(200, sales, "POST", order(held.id(), "reject"), body{"note": "too much for this account"})
	eq(t, "rejecting frees the stock", e.free("YER-1000"), 400)

	ok := e.submitted(rosa, "approved", "YER-1000", 2)
	e.must(201, depot, "POST", order(ok.id(), "shipments"), body{"lines": lines("YER-1000", 2)})
	e.advance(6 * 24 * time.Hour)
	eq(t, "not due yet", e.account(rosa)["overdue"], "0.00")
	e.advance(24 * time.Hour)
	eq(t, "due after seven days", e.account(rosa)["overdue"], "76000.00")

	held = e.submitted(rosa, "pending_approval", "ALF-0050", 1)
	eq(t, "reason", held.body["holds"].([]any)[0], "overdue_balance")
	e.must(200, sales, "POST", order(held.id(), "approve"), body{"note": "pays tomorrow"})

	path := "/v2/accounts/" + itoa(int(e.account(rosa)["id"].(float64))) + "/payments"
	e.must(201, sales, "POST", path, body{"amount": "80000", "detail": "Transfer 1187"})
	acc := e.account(rosa)
	eq(t, "paid", acc["overdue"], "0.00")
	eq(t, "the extra stays in favour", acc["balance"], "-4000.00")
	e.submitted(rosa, "approved", "ALF-0050", 1)
}

func TestSuspendedAccountCantOrder(t *testing.T) {
	e := setup(t)
	id := e.draft(ceibo, "YER-1000", 1)
	path := "/v2/accounts/" + itoa(int(e.account(ceibo)["id"].(float64))) + "/credit"
	e.must(200, admin, "PUT", path, body{"credit_limit": "1500000", "suspended": true})
	eq(t, "code", e.do(ceibo, "POST", order(id, "submit"), body{}).code(), "account_suspended")
}

func TestUnapprovedOrdersExpire(t *testing.T) {
	e := setup(t)
	held := e.submitted(rosa, "pending_approval", "YER-1000", 6)
	e.advance(71 * time.Hour)
	if err := e.svc.Maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	eq(t, "still waiting", e.free("YER-1000"), 394)
	e.advance(2 * time.Hour)
	if err := e.svc.Maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	eq(t, "stock is free again", e.free("YER-1000"), 400)
	eq(t, "status", e.must(200, rosa, "GET", order(held.id(), ""), nil).body["status"], "cancelled")
}

func TestShortageListsEveryProduct(t *testing.T) {
	e := setup(t)
	id := e.draft(litoral, "ALF-0050", 91, "DET-0750", 181, "YER-1000", 1)
	r := e.do(litoral, "POST", order(id, "submit"), body{})
	eq(t, "code", r.code(), "insufficient_stock")
	eq(t, "products", len(r.body["details"].([]any)), 2)
	eq(t, "nothing was reserved", e.free("YER-1000"), 400)

	e.must(201, depot, "POST", "/v2/stock/receipts", body{"detail": "Invoice 55", "lines": lines("ALF-0050", 1, "DET-0750", 1)})
	e.must(200, litoral, "POST", order(id, "submit"), body{})
	eq(t, "exactly enough", e.free("ALF-0050"), 0)
}

func TestDraftEditing(t *testing.T) {
	e := setup(t)
	id := e.draft(ceibo, "YER-1000", 1)
	o := e.must(200, ceibo, "PUT", order(id, "lines"), body{"lines": lines("ARR-1000", 3)}).body
	eq(t, "lines were replaced", len(o["lines"].([]any)), 1)
	if r := e.do(ceibo, "PUT", order(id, "lines"), body{"lines": lines("NOPE-1", 3)}); r.status != 400 {
		t.Errorf("unknown product: %d", r.status)
	}
	eq(t, "a failed edit changes nothing", len(e.must(200, ceibo, "GET", order(id, ""), nil).body["lines"].([]any)), 1)
	e.must(200, ceibo, "POST", order(id, "submit"), body{})
	eq(t, "firm orders can't be edited", e.do(ceibo, "PUT", order(id, "lines"), body{"lines": lines("ARR-1000", 1)}).code(), "invalid_status")
}

// parallel runs fn n times at once and counts the results by status.
func parallel(n int, fn func(i int) int) map[int]int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[int]int{}
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			status := fn(i)
			mu.Lock()
			got[status]++
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	return got
}

func TestLastCasesAreSoldOnce(t *testing.T) {
	e := setup(t)
	// Different accounts, so they don't simply take turns on the account.
	buyers := []string{ceibo, rosa, litoral}
	ids := make([]int, 21)
	for i := range ids {
		ids[i] = e.draft(buyers[i%3], "ALF-0050", 9) // 90 on the shelf: ten orders fit
	}
	got := parallel(len(ids), func(i int) int { return e.do(buyers[i%3], "POST", order(ids[i], "submit"), body{}).status })
	eq(t, "accepted", got[200], 10)
	eq(t, "refused", got[409], 11)
	eq(t, "left", e.free("ALF-0050"), 0)
}

func TestConcurrentOrdersShareTheCreditLimit(t *testing.T) {
	e := setup(t)
	// One case is 38,000.00 and the limit is 200,000.00: five fit.
	ids := make([]int, 12)
	for i := range ids {
		ids[i] = e.draft(rosa, "YER-1000", 1)
	}
	var approved atomic.Int64
	parallel(len(ids), func(i int) int {
		r := e.do(rosa, "POST", order(ids[i], "submit"), body{})
		if r.body["status"] == "approved" {
			approved.Add(1)
		}
		return r.status
	})
	eq(t, "approved", approved.Load(), int64(5))
}

func TestOppositeProductOrdersDontDeadlock(t *testing.T) {
	e := setup(t)
	buyers := []string{ceibo, litoral}
	ids := make([]int, 24)
	for i := range ids {
		if i%2 == 0 {
			ids[i] = e.draft(buyers[i%2], "YER-1000", 1, "ACE-0900", 1)
		} else {
			ids[i] = e.draft(buyers[i%2], "ACE-0900", 1, "YER-1000", 1)
		}
	}
	e.token(depot) // parallel logins would hit the attempt limit
	got := parallel(len(ids)*2, func(i int) int {
		if i < len(ids) {
			return e.do(buyers[i%2], "POST", order(ids[i], "submit"), body{}).status
		}
		return e.do(depot, "POST", "/v2/stock/receipts", body{"detail": "x", "lines": lines("YER-1000", 1, "ACE-0900", 1)}).status
	})
	eq(t, "submitted", got[200], len(ids))
	eq(t, "received", got[201], len(ids))
}

func TestConcurrentShipmentsNeverExceedTheOrder(t *testing.T) {
	e := setup(t)
	id := e.submitted(litoral, "approved", "YER-1000", 5).id()
	got := parallel(10, func(int) int {
		return e.do(depot, "POST", order(id, "shipments"), body{"lines": lines("YER-1000", 1)}).status
	})
	eq(t, "shipped", got[201], 5)
	eq(t, "status", e.must(200, litoral, "GET", order(id, ""), nil).body["status"], "completed")
}

func TestCancelAndShipRace(t *testing.T) {
	e := setup(t)
	for range 5 {
		id := e.submitted(litoral, "approved", "YER-1000", 2).id()
		got := parallel(2, func(i int) int {
			if i == 0 {
				return e.do(litoral, "POST", order(id, "cancel"), nil).status
			}
			return e.do(depot, "POST", order(id, "shipments"), body{"lines": lines("YER-1000", 2)}).status
		})
		eq(t, "exactly one wins", got[409], 1)
	}
}
