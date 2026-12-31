package webhook

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ccchimi/storefront-api/internal/testdb"
)

const secret = "a-secret-for-tests"

func TestDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testdb.New(t)
	now := time.Now()

	var mu sync.Mutex
	received := map[string]int{}
	down := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Webhook-Signature") != Sign(secret, r.Header.Get("Webhook-Timestamp"), body) {
			t.Error("the signature doesn't match")
		}
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		received[r.Header.Get("Webhook-Id")]++
	}))
	defer srv.Close()

	for range 25 {
		if _, err := pool.Exec(ctx, `INSERT INTO events (type, payload, created_at, next_attempt_at) VALUES ('test', '{"a": 1}', $1, $1)`, now); err != nil {
			t.Fatal(err)
		}
	}
	d := &Dispatcher{Pool: pool, URL: srv.URL, Secret: secret, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}
	drain := func() (sent int) {
		var wg sync.WaitGroup
		for range 3 { // several instances at once
			wg.Go(func() {
				for {
					n, err := d.DeliverBatch(ctx)
					if err != nil {
						t.Error(err)
					}
					if n == 0 || err != nil {
						return
					}
					mu.Lock()
					sent += n
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		return sent
	}

	if n := drain(); n != 25 {
		t.Fatalf("tried %d events, want 25", n)
	}
	if n := drain(); n != 0 {
		t.Fatalf("retried %d events without waiting", n)
	}
	down, now = false, now.Add(3*time.Second)
	if n := drain(); n != 25 || len(received) != 25 {
		t.Fatalf("retried %d and %d arrived, want 25", n, len(received))
	}
	for id, times := range received {
		if times != 1 {
			t.Errorf("event %s arrived %d times", id, times)
		}
	}
	now = now.Add(24 * time.Hour)
	if n := drain(); n != 0 {
		t.Errorf("%d delivered events were sent again", n)
	}
}

func TestGivesUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testdb.New(t)
	now := time.Now()
	if _, err := pool.Exec(ctx, `INSERT INTO events (type, payload, created_at, next_attempt_at) VALUES ('test', '{}', $1, $1)`, now); err != nil {
		t.Fatal(err)
	}
	d := &Dispatcher{Pool: pool, URL: "http://127.0.0.1:1", Secret: secret, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}
	tries := 0
	for range maxAttempts + 5 {
		n, err := d.DeliverBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tries += n
		now = now.Add(time.Hour)
	}
	if tries != maxAttempts {
		t.Errorf("tried %d times, want %d", tries, maxAttempts)
	}
	var lastError string
	if err := pool.QueryRow(ctx, `SELECT last_error FROM events WHERE delivered_at IS NULL`).Scan(&lastError); err != nil || lastError == "" {
		t.Errorf("the reason wasn't kept: %q, %v", lastError, err)
	}
}
