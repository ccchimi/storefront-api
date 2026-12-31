// Package webhook delivers recorded events to an external system.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxAttempts = 10
	// Longer than the HTTP timeout times the batch, so nobody else picks up an
	// event that is still being delivered.
	lease     = 2 * time.Minute
	batchSize = 10
)

// Dispatcher sends events to one URL. Several can run at the same time.
type Dispatcher struct {
	Pool   *pgxpool.Pool
	URL    string
	Secret string
	Log    *slog.Logger
	Client *http.Client // default: 10 s timeout, no redirects
	Now    func() time.Time
}

type event struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
	attempts  int
}

// Run delivers events until the context ends.
func (d *Dispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		n, err := d.DeliverBatch(ctx)
		if err != nil && ctx.Err() == nil {
			d.Log.Error("deliver events", "err", err)
		}
		if n == batchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// DeliverBatch claims the events that are due and sends them. A crash between
// sending and recording it means the event is sent again, so receivers must
// ignore repeated IDs. Events can also arrive out of order after a retry.
func (d *Dispatcher) DeliverBatch(ctx context.Context) (int, error) {
	now := d.now()
	rows, err := d.Pool.Query(ctx, `
		UPDATE events SET attempts = attempts + 1, next_attempt_at = $2
		WHERE id IN (SELECT id FROM events WHERE next_attempt_at <= $1 ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING id, type, created_at, payload, attempts`, now, now.Add(lease), batchSize)
	if err != nil {
		return 0, err
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event, error) {
		var e event
		return e, row.Scan(&e.ID, &e.Type, &e.CreatedAt, &e.Data, &e.attempts)
	})
	if err != nil {
		return 0, err
	}
	for _, e := range events {
		if err := d.deliver(ctx, e); err != nil {
			return len(events), err
		}
	}
	return len(events), nil
}

func (d *Dispatcher) deliver(ctx context.Context, e event) error {
	sendErr := d.send(ctx, e)
	if ctx.Err() != nil {
		return ctx.Err() // shutting down; the lease will expire and it'll be retried
	}
	if sendErr == nil {
		_, err := d.Pool.Exec(ctx, `UPDATE events SET delivered_at = $2, next_attempt_at = NULL, last_error = NULL WHERE id = $1`, e.ID, d.now())
		return err
	}
	var next *time.Time
	if e.attempts < maxAttempts {
		at := d.now().Add(time.Second << e.attempts) // 2 s, 4 s ... about 9 min
		next = &at
	}
	d.Log.Warn("event not delivered", "id", e.ID, "attempt", e.attempts, "gave_up", next == nil, "err", sendErr)
	_, err := d.Pool.Exec(ctx, `UPDATE events SET next_attempt_at = $2, last_error = $3 WHERE id = $1`, e.ID, next, sendErr.Error())
	return err
}

var defaultClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (d *Dispatcher) send(ctx context.Context, e event) error {
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	timestamp := strconv.FormatInt(d.now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Webhook-Id", strconv.FormatInt(e.ID, 10))
	req.Header.Set("Webhook-Timestamp", timestamp)
	req.Header.Set("Webhook-Signature", Sign(d.Secret, timestamp, body))
	client := d.Client
	if client == nil {
		client = defaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	if err := res.Body.Close(); err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("receiver answered %d", res.StatusCode)
	}
	return nil
}

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Sign is the signature of a delivery. The timestamp is part of it, so a
// captured request can't be replayed later with a new date.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// ErrSecret is returned when the shared secret is too short to be useful.
var ErrSecret = errors.New("WEBHOOK_SECRET must have at least 16 characters")
