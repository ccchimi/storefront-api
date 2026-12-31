// Command demo walks through a whole order against a running API with the
// demo data: go run ./cmd/demo [-orders 500]
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"
)

var base = flag.String("url", "http://localhost:8000", "address of the API")

type object = map[string]any

func main() {
	orders := flag.Int("orders", 0, "also submit this many orders, 16 at a time, and measure it")
	flag.Parse()
	if err := run(*orders); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type client struct{ token string }

func (c client) do(method, path string, in any) (object, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, *base+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Idempotency-Key", rand.Text())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var out object
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s %s: %d: %w", method, path, res.StatusCode, err)
	}
	if res.StatusCode >= 300 {
		return out, fmt.Errorf("%s %s: %d %v", method, path, res.StatusCode, out)
	}
	return out, nil
}

func login(email string) (client, error) {
	s, err := client{}.do("POST", "/v2/sessions", object{"email": email, "password": "demo-mayorista"})
	if err != nil {
		return client{}, err
	}
	return client{s["token"].(string)}, nil
}

func run(orders int) error {
	for i := 0; ; i++ {
		if _, err := (client{}).do("GET", "/health/ready", nil); err == nil {
			break
		} else if i == 60 {
			return fmt.Errorf("the API isn't ready; did you run docker compose up -d --build? %w", err)
		}
		time.Sleep(time.Second)
	}
	var people [4]client
	for i, email := range []string{"rosa@donarosa.test", "compras@litoral.test", "ventas@distribuidora.test", "deposito@distribuidora.test"} {
		var err error
		if people[i], err = login(email); err != nil {
			return err
		}
	}
	rosa, litoral, sales, warehouse := people[0], people[1], people[2], people[3]

	const cases = 60 // over Rosa's credit limit
	line := func(n int) object { return object{"lines": []object{{"sku": "ARR-1000", "cases": n}}} }
	if _, err := warehouse.do("POST", "/v2/stock/receipts", object{"detail": "Demo", "lines": line(cases + orders)["lines"]}); err != nil {
		return err
	}
	for name, c := range map[string]client{"Rosa": rosa, "Litoral": litoral} {
		catalog, err := c.do("GET", "/v2/catalog?search=ARR-1000", nil)
		if err != nil {
			return err
		}
		fmt.Printf("%s pays %v a unit for rice\n", name, catalog["items"].([]any)[0].(object)["unit_price"])
	}

	draft, err := rosa.do("POST", "/v2/orders", line(cases))
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/v2/orders/%.0f", draft["id"])
	steps := []struct {
		who        client
		what, path string
		in         any
	}{
		{rosa, "Rosa submits the order", path + "/submit", object{"expected_total": draft["total"]}},
		{sales, "Sales approves it", path + "/approve", object{"note": "Good customer"}},
		{warehouse, "The warehouse ships a part", path + "/shipments", line(cases / 2)},
		{warehouse, "and then the rest", path + "/shipments", line(cases / 2)},
		{warehouse, "Two cases come back", path + "/returns", object{"reason": "Broken bags", "restock": false, "lines": line(2)["lines"]}},
	}
	for _, s := range steps {
		out, err := s.who.do("POST", s.path, s.in)
		if err != nil {
			return err
		}
		fmt.Printf("%-28s", s.what)
		for _, k := range []string{"status", "order_status", "holds", "total", "amount"} {
			if v, ok := out[k]; ok {
				fmt.Printf(" %s=%v", k, v)
			}
		}
		fmt.Println()
	}
	account, err := sales.do("POST", fmt.Sprintf("/v2/accounts/%.0f/payments", draft["account_id"]), object{"amount": "841000.00", "detail": "Transfer"})
	if err != nil {
		return err
	}
	fmt.Printf("%-28s balance=%v\n", "Rosa pays", account["balance"])
	if orders > 0 {
		return measure(litoral, line(1), orders)
	}
	return nil
}

func measure(c client, in object, n int) error {
	jobs := make(chan struct{}, n)
	for range n {
		jobs <- struct{}{}
	}
	close(jobs)
	var mu sync.Mutex
	var times []time.Duration
	var failed error
	var wg sync.WaitGroup
	start := time.Now()
	for range 16 {
		wg.Go(func() {
			for range jobs {
				t := time.Now()
				o, err := c.do("POST", "/v2/orders", in)
				if err == nil {
					_, err = c.do("POST", fmt.Sprintf("/v2/orders/%.0f/submit", o["id"]), object{})
				}
				mu.Lock()
				times = append(times, time.Since(t))
				if err != nil {
					failed = err
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	total := time.Since(start)
	slices.Sort(times)
	fmt.Printf("%d orders created and submitted in %.1fs: %.0f/s, p95 %dms\n", n, total.Seconds(), float64(n)/total.Seconds(), times[n*95/100].Milliseconds())
	return failed
}
