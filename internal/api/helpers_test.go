package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ccchimi/storefront-api/internal/testdb"
	"github.com/ccchimi/storefront-api/internal/wholesale"
)

const (
	ceibo   = "compras@elceibo.test"
	rosa    = "rosa@donarosa.test"
	litoral = "compras@litoral.test"
	sales   = "ventas@distribuidora.test"
	depot   = "deposito@distribuidora.test"
	admin   = "admin@distribuidora.test"
)

type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	svc    *wholesale.Service
	url    string
	offset atomic.Int64 // how far the clock was moved
	keys   atomic.Int64
	tokens sync.Map
}

type body = map[string]any

func setup(t *testing.T) *env {
	t.Parallel()
	e := &env{t: t, pool: testdb.New(t)}
	e.svc = wholesale.New(e.pool, wholesale.Config{HashIterations: 10, Now: func() time.Time {
		return time.Now().Add(time.Duration(e.offset.Load()))
	}})
	if err := e.svc.Seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial := e.shelf()
	srv := httptest.NewServer(New(e.svc, slog.New(slog.NewTextHandler(io.Discard, nil)), prometheus.NewRegistry()).Handler())
	e.url = srv.URL
	t.Cleanup(func() {
		srv.Close()
		e.checkInvariants(initial)
	})
	return e
}

func (e *env) shelf() int {
	return e.number(`SELECT sum(on_hand) FROM products`)
}

// checkInvariants runs after every test, whatever it was about.
func (e *env) checkInvariants(initial int) {
	if n := e.number(`
		SELECT count(*) FROM products p WHERE reserved <> (
			SELECT coalesce(sum(l.cases - l.shipped - l.dropped), 0) FROM order_lines l JOIN orders o ON o.id = l.order_id
			WHERE l.sku = p.sku AND o.status IN ('pending_approval', 'approved', 'partially_shipped'))`); n != 0 {
		e.t.Errorf("%d products have reserved stock that no order explains", n)
	}
	if moved := e.number(`SELECT coalesce(sum(cases), 0) FROM stock_movements`); e.shelf() != initial+moved {
		e.t.Errorf("stock changed by %d but the movements add up to %d", e.shelf()-initial, moved)
	}
	if n := e.number(`
		SELECT count(*) FROM orders o WHERE
			coalesce((SELECT sum(l.shipped * l.pack_size * l.unit_price) FROM order_lines l WHERE l.order_id = o.id), 0)
			<> coalesce((SELECT sum(amount) FROM account_entries e WHERE e.order_id = o.id AND kind = 'charge'), 0)`); n != 0 {
		e.t.Errorf("%d orders were charged a different amount than what was shipped", n)
	}
}

func (e *env) number(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) advance(d time.Duration) {
	e.offset.Add(int64(d))
	e.tokens.Clear()
}

type response struct {
	status int
	header http.Header
	body   body
}

func (r response) code() string { s, _ := r.body["code"].(string); return s }
func (r response) id() int      { return int(r.body["id"].(float64)) }
func (r response) items() []any { return r.body["items"].([]any) }

func (e *env) send(token, key, method, path string, in any) response {
	e.t.Helper()
	raw, isRaw := in.(string)
	if !isRaw && in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			e.t.Fatal(err)
		}
		raw = string(b)
	}
	req, err := http.NewRequest(method, e.url+path, bytes.NewBufferString(raw))
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Error(err)
		return response{body: body{}}
	}
	defer func() { _ = res.Body.Close() }()
	out := response{status: res.StatusCode, header: res.Header, body: body{}}
	if b, _ := io.ReadAll(res.Body); len(b) > 0 && json.Unmarshal(b, &out.body) != nil {
		out.body["raw"] = string(b)
	}
	return out
}

func (e *env) token(email string) string {
	e.t.Helper()
	if t, ok := e.tokens.Load(email); ok {
		return t.(string)
	}
	r := e.send("", "", "POST", "/v2/sessions", body{"email": email, "password": wholesale.DemoPassword})
	if r.status != 201 {
		e.t.Fatalf("login as %s: %d %v", email, r.status, r.body)
	}
	e.tokens.Store(email, r.body["token"])
	return r.body["token"].(string)
}

// do sends a request with a fresh idempotency key.
func (e *env) do(as, method, path string, in any) response {
	e.t.Helper()
	return e.send(e.token(as), "test-key-"+itoa(int(e.keys.Add(1))), method, path, in)
}

func (e *env) must(status int, as, method, path string, in any) response {
	e.t.Helper()
	r := e.do(as, method, path, in)
	if r.status != status {
		e.t.Fatalf("%s %s: got %d %v, want %d", method, path, r.status, r.body, status)
	}
	return r
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func order(id int, action string) string {
	if action != "" {
		action = "/" + action
	}
	return "/v2/orders/" + itoa(id) + action
}

func lines(pairs ...any) []body {
	var out []body
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, body{"sku": pairs[i], "cases": pairs[i+1]})
	}
	return out
}

func (e *env) draft(as string, pairs ...any) int {
	e.t.Helper()
	return e.must(201, as, "POST", "/v2/orders", body{"lines": lines(pairs...)}).id()
}

func (e *env) submitted(as, wantStatus string, pairs ...any) response {
	e.t.Helper()
	r := e.must(200, as, "POST", order(e.draft(as, pairs...), "submit"), body{})
	if r.body["status"] != wantStatus {
		e.t.Fatalf("order is %v with holds %v, want %s", r.body["status"], r.body["holds"], wantStatus)
	}
	return r
}

func (e *env) account(as string) body {
	e.t.Helper()
	id := int(e.must(200, as, "GET", "/v2/me", nil).body["account_id"].(float64))
	return e.must(200, as, "GET", "/v2/accounts/"+itoa(id), nil).body
}

func (e *env) free(sku string) int {
	return e.number(`SELECT on_hand - reserved FROM products WHERE sku = $1`, sku)
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// discard is a registry for tests that don't look at metrics.
type discard struct{ prometheus.Registerer }

func (discard) MustRegister(...prometheus.Collector) {}
