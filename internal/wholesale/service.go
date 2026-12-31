// Package wholesale holds the business rules: ordering, credit, stock,
// deliveries and accounts. It knows nothing about HTTP.
//
// Every operation that changes something locks rows in the same order (order,
// account, products by SKU), so concurrent operations wait for each other but
// never deadlock.
package wholesale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Service runs the use cases against PostgreSQL.
type Service struct {
	pool *pgxpool.Pool
	cfg  Config
}

// Config holds the business settings. Zero values get defaults.
type Config struct {
	Now            func() time.Time
	SessionTTL     time.Duration // default 12h
	ApprovalWindow time.Duration // default 72h: how long a held order keeps its stock
	MaxAttempts    int           // default 8 failed logins...
	AttemptWindow  time.Duration // ...every 10 minutes
	HashIterations int           // default auth.DefaultIterations
}

// New returns a Service. The caller owns the pool.
func New(pool *pgxpool.Pool, cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	if cfg.ApprovalWindow == 0 {
		cfg.ApprovalWindow = 72 * time.Hour
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 8
	}
	if cfg.AttemptWindow == 0 {
		cfg.AttemptWindow = 10 * time.Minute
	}
	return &Service{pool: pool, cfg: cfg}
}

// Ping reports whether the database answers.
func (s *Service) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Kind groups errors by how a caller should react.
type Kind int

const (
	Invalid Kind = iota
	Unauthenticated
	Forbidden
	NotFound
	Conflict
	Unprocessable
	Throttled
)

// Error is an expected refusal. Code is stable; clients can rely on it.
type Error struct {
	Kind    Kind
	Code    string
	Message string
	Fields  map[string]string
	Details any
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func fail(kind Kind, code, format string, args ...any) *Error {
	return &Error{Kind: kind, Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(field, message string) *Error {
	return &Error{Kind: Invalid, Code: "validation_failed", Message: "The request has invalid fields", Fields: map[string]string{field: message}}
}

// Role decides what a user can do.
type Role string

const (
	Buyer     Role = "buyer"
	Sales     Role = "sales"
	Warehouse Role = "warehouse"
	Admin     Role = "admin"
)

// Actor is whoever is performing an operation.
type Actor struct {
	ID        int64  `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	Role      Role   `json:"role"`
	AccountID *int64 `json:"account_id,omitempty"`
}

// require lets admins do everything, and the listed roles, this.
func (a Actor) require(roles ...Role) error {
	if a.Role == Admin || slices.Contains(roles, a.Role) {
		return nil
	}
	return fail(Forbidden, "forbidden", "Your role can't do this")
}

func (a Actor) canSee(accountID int64) bool {
	return a.Role != Buyer || (a.AccountID != nil && *a.AccountID == accountID)
}

// querier is what a pool and a transaction have in common.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Service) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Better to answer "try again" than to pile up connections behind a stuck row.
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
			return err
		}
		return fn(tx)
	})
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) && pg.Code == "55P03" {
		return fail(Conflict, "busy", "Another operation is using the same data; try again")
	}
	return err
}

// Request identifies a write so that repeating it is harmless.
type Request struct {
	Key         string
	Fingerprint string // hash of everything that makes the request what it is
}

// Reply is a response exactly as it was first sent.
type Reply struct {
	Status   int
	Body     []byte
	Replayed bool
}

// Once runs fn and stores its result under the key in the same transaction.
//
// A concurrent request with the same key waits on the unique index until the
// first one finishes: if it committed, the stored reply is returned; if it
// failed, nothing was stored and the second one runs normally. That's why
// there is no "in progress" state to clean up after a crash.
func (s *Service) Once(ctx context.Context, actor Actor, req Request, status int, fn func(pgx.Tx) (any, error)) (Reply, error) {
	if len(req.Key) < 8 || len(req.Key) > 100 {
		return Reply{}, invalid("Idempotency-Key", "header is required, 8 to 100 characters")
	}
	reply := Reply{Status: status}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO idempotency_keys (user_id, key, fingerprint, created_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, actor.ID, req.Key, req.Fingerprint, s.cfg.Now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var fingerprint string
			err := tx.QueryRow(ctx, `SELECT fingerprint, status, body FROM idempotency_keys WHERE user_id = $1 AND key = $2`,
				actor.ID, req.Key).Scan(&fingerprint, &reply.Status, &reply.Body)
			if err != nil {
				return err
			}
			if fingerprint != req.Fingerprint {
				return fail(Unprocessable, "key_reused", "That Idempotency-Key was already used for a different request")
			}
			reply.Replayed = true
			return nil
		}
		result, err := fn(tx)
		if err != nil {
			return err
		}
		if reply.Body, err = json.Marshal(result); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE idempotency_keys SET status = $3, body = $4 WHERE user_id = $1 AND key = $2`,
			actor.ID, req.Key, reply.Status, reply.Body)
		return err
	})
	return reply, err
}

// emit records an event next to the change it describes, so neither can
// exist without the other. The webhook package delivers it later.
func (s *Service) emit(ctx context.Context, tx pgx.Tx, kind string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	_, err = tx.Exec(ctx, `INSERT INTO events (type, payload, created_at, next_attempt_at) VALUES ($1, $2, $3, $3)`, kind, body, now)
	return err
}

// Maintain releases stock held by orders nobody approved in time and deletes
// expired rows. It's safe to run from several instances at once.
func (s *Service) Maintain(ctx context.Context) error {
	now := s.cfg.Now()
	rows, err := s.pool.Query(ctx, `SELECT id FROM orders WHERE status = 'pending_approval' AND submitted_at < $1`, now.Add(-s.cfg.ApprovalWindow))
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.expire(ctx, id); err != nil {
			return fmt.Errorf("expire order %d: %w", id, err)
		}
	}
	for _, sql := range []string{
		`DELETE FROM sessions WHERE expires_at < $1`,
		`DELETE FROM login_attempts WHERE at < $1::timestamptz - interval '1 day'`,
		`DELETE FROM idempotency_keys WHERE created_at < $1::timestamptz - interval '7 days'`,
	} {
		if _, err := s.pool.Exec(ctx, sql, now); err != nil {
			return err
		}
	}
	return nil
}
