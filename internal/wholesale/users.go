package wholesale

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ccchimi/storefront-api/internal/auth"
)

// Session is a fresh login.
type Session struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	User      Actor     `json:"user"`
}

// Checked when the email doesn't exist, so that answer takes as long as a wrong password.
var decoy = sync.OnceValue(func() string {
	hash, err := auth.Hasher{}.Hash("no such user")
	if err != nil {
		panic(err)
	}
	return hash
})

// Login checks the credentials and opens a session.
//
// The attempt is counted before the password is checked, and forgotten if it
// was right. Counting afterwards would let a burst of parallel guesses through.
func (s *Service) Login(ctx context.Context, email, password string) (Session, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	now := s.cfg.Now()

	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, email); err != nil {
			return err
		}
		var attempts int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM login_attempts WHERE email = $1 AND at > $2`,
			email, now.Add(-s.cfg.AttemptWindow)).Scan(&attempts)
		if err != nil {
			return err
		}
		if attempts >= s.cfg.MaxAttempts {
			return fail(Throttled, "too_many_attempts", "Too many failed logins; wait a few minutes")
		}
		_, err = tx.Exec(ctx, `INSERT INTO login_attempts VALUES ($1, $2)`, email, now)
		return err
	})
	if err != nil {
		return Session{}, err
	}

	var user Actor
	var hash string
	err = s.pool.QueryRow(ctx, `SELECT id, email, name, role, account_id, password_hash FROM users WHERE lower(email) = $1`, email).
		Scan(&user.ID, &user.Email, &user.Name, &user.Role, &user.AccountID, &hash)
	unknown := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !unknown {
		return Session{}, err
	}
	if unknown {
		hash = decoy()
	}
	if !auth.Verify(hash, password) || unknown {
		return Session{}, fail(Unauthenticated, "invalid_credentials", "Email or password is incorrect")
	}

	token, tokenHash := auth.NewToken()
	expires := now.Add(s.cfg.SessionTTL)
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM login_attempts WHERE email = $1`, email); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO sessions VALUES ($1, $2, $3)`, tokenHash, user.ID, expires)
		return err
	})
	return Session{Token: token, ExpiresAt: expires.UTC(), User: user}, err
}

// Authenticate returns the user behind a token.
func (s *Service) Authenticate(ctx context.Context, token string) (Actor, error) {
	var a Actor
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.name, u.role, u.account_id FROM sessions JOIN users u ON u.id = user_id
		WHERE token_hash = $1 AND expires_at > $2`, auth.HashToken(token), s.cfg.Now()).
		Scan(&a.ID, &a.Email, &a.Name, &a.Role, &a.AccountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, fail(Unauthenticated, "invalid_session", "The session is invalid or expired")
	}
	return a, err
}

// Logout ends a session.
func (s *Service) Logout(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, auth.HashToken(token))
	return err
}

// NewUser is what it takes to give someone access.
type NewUser struct {
	Email     string `json:"email"`
	Name      string `json:"name"`
	Password  string `json:"password"`
	Role      Role   `json:"role"`
	AccountID *int64 `json:"account_id"`
}

// CreateUser gives someone access.
func (s *Service) CreateUser(ctx context.Context, actor Actor, in NewUser) (Actor, error) {
	if err := actor.require(); err != nil {
		return Actor{}, err
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	name := strings.TrimSpace(in.Name)
	local, domain, _ := strings.Cut(email, "@")
	switch {
	case len(email) > 254 || local == "" || !strings.Contains(domain, "."):
		return Actor{}, invalid("email", "must be a valid email address")
	case name == "" || len(name) > 120:
		return Actor{}, invalid("name", "is required, up to 120 characters")
	case len(in.Password) < 12 || len(in.Password) > 200:
		return Actor{}, invalid("password", "must have between 12 and 200 characters")
	case in.Role != Buyer && in.Role != Sales && in.Role != Warehouse && in.Role != Admin:
		return Actor{}, invalid("role", "must be buyer, sales, warehouse or admin")
	case (in.Role == Buyer) != (in.AccountID != nil):
		return Actor{}, invalid("account_id", "is required for buyers and not allowed for staff")
	}
	hash, err := auth.Hasher{Iterations: s.cfg.HashIterations}.Hash(in.Password)
	if err != nil {
		return Actor{}, err
	}
	out := Actor{Email: email, Name: name, Role: in.Role, AccountID: in.AccountID}
	err = s.pool.QueryRow(ctx, `INSERT INTO users (email, name, role, account_id, password_hash) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		email, name, in.Role, in.AccountID, hash).Scan(&out.ID)
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return Actor{}, fail(Conflict, "email_taken", "There is already a user with that email")
		case "23503":
			return Actor{}, invalid("account_id", "doesn't exist")
		}
	}
	return out, err
}
