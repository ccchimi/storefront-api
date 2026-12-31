package wholesale

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ccchimi/storefront-api/internal/money"
)

// Account is a customer company and where it stands with us.
type Account struct {
	ID          int64       `json:"id"`
	Name        string      `json:"name"`
	TaxID       string      `json:"tax_id"`
	PriceList   string      `json:"price_list"`
	PaymentDays int         `json:"payment_days"`
	Suspended   bool        `json:"suspended"`
	CreditLimit money.Cents `json:"credit_limit"`
	Balance     money.Cents `json:"balance"`   // delivered and unpaid
	Overdue     money.Cents `json:"overdue"`   // the part of the balance that is past due
	Committed   money.Cents `json:"committed"` // approved, waiting to be delivered
	Available   money.Cents `json:"available"` // negative when over the limit
}

// Overdue applies payments to the oldest charges first, which reduces to:
// everything past due, minus everything ever paid or credited.
const accountQuery = `
	SELECT a.id, a.name, a.tax_id, a.price_list, a.payment_days, a.suspended, a.credit_limit,
	       e.balance, greatest(0, e.past_due + e.paid), c.committed,
	       a.credit_limit - e.balance - c.committed
	FROM accounts a
	CROSS JOIN LATERAL (
		SELECT coalesce(sum(amount), 0)::bigint AS balance,
		       coalesce(sum(amount) FILTER (WHERE due_at <= $1), 0)::bigint AS past_due,
		       coalesce(sum(amount) FILTER (WHERE amount < 0), 0)::bigint AS paid
		FROM account_entries WHERE account_id = a.id) e
	CROSS JOIN LATERAL (
		SELECT coalesce(sum((l.cases - l.shipped - l.dropped) * l.pack_size * l.unit_price), 0)::bigint AS committed
		FROM orders o JOIN order_lines l ON l.order_id = o.id
		WHERE o.account_id = a.id AND o.status IN ('approved', 'partially_shipped')) c`

func scanAccount(row pgx.CollectableRow) (Account, error) {
	var a Account
	err := row.Scan(&a.ID, &a.Name, &a.TaxID, &a.PriceList, &a.PaymentDays, &a.Suspended, &a.CreditLimit,
		&a.Balance, &a.Overdue, &a.Committed, &a.Available)
	return a, err
}

func (s *Service) account(ctx context.Context, q querier, id int64) (Account, error) {
	rows, err := q.Query(ctx, accountQuery+` WHERE a.id = $2`, s.cfg.Now(), id)
	if err != nil {
		return Account{}, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanAccount)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, fail(NotFound, "account_not_found", "The account doesn't exist")
	}
	return a, err
}

// lockAccount makes operations on the same account take turns. The figures are
// read after the lock is granted, so they include whatever the previous one did.
func (s *Service) lockAccount(ctx context.Context, tx pgx.Tx, id int64) (Account, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
		return Account{}, err
	}
	return s.account(ctx, tx, id)
}

// Account returns one account. A buyer asking for someone else's gets the
// same answer as if it didn't exist.
func (s *Service) Account(ctx context.Context, actor Actor, id int64) (Account, error) {
	if !actor.canSee(id) {
		return Account{}, fail(NotFound, "account_not_found", "The account doesn't exist")
	}
	return s.account(ctx, s.pool, id)
}

// Accounts lists every account, for staff.
func (s *Service) Accounts(ctx context.Context, actor Actor) ([]Account, error) {
	if err := actor.require(Sales); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, accountQuery+` ORDER BY a.name, a.id`, s.cfg.Now())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanAccount)
}

// NewAccount is what it takes to open an account.
type NewAccount struct {
	Name        string      `json:"name"`
	TaxID       string      `json:"tax_id"`
	PriceList   string      `json:"price_list"`
	PaymentDays int         `json:"payment_days"`
	CreditLimit money.Cents `json:"credit_limit"`
}

// CreateAccount opens an account.
func (s *Service) CreateAccount(ctx context.Context, actor Actor, in NewAccount) (Account, error) {
	if err := actor.require(); err != nil {
		return Account{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	taxID := strings.ReplaceAll(in.TaxID, "-", "")
	switch {
	case in.Name == "" || len(in.Name) > 120:
		return Account{}, invalid("name", "is required, up to 120 characters")
	case !ValidCUIT(taxID):
		return Account{}, invalid("tax_id", "must be a valid CUIT")
	case in.PaymentDays < 0 || in.PaymentDays > 180:
		return Account{}, invalid("payment_days", "must be between 0 and 180")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO accounts (name, tax_id, price_list, payment_days, credit_limit) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		in.Name, taxID, in.PriceList, in.PaymentDays, in.CreditLimit).Scan(&id)
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			return Account{}, fail(Conflict, "tax_id_taken", "There is already an account with that CUIT")
		case "23503":
			return Account{}, invalid("price_list", "doesn't exist")
		}
	}
	if err != nil {
		return Account{}, err
	}
	return s.account(ctx, s.pool, id)
}

// SetCredit changes the credit limit and whether the account can order.
func (s *Service) SetCredit(ctx context.Context, actor Actor, id int64, limit money.Cents, suspended bool) (Account, error) {
	if err := actor.require(); err != nil {
		return Account{}, err
	}
	if _, err := s.pool.Exec(ctx, `UPDATE accounts SET credit_limit = $2, suspended = $3 WHERE id = $1`, id, limit, suspended); err != nil {
		return Account{}, err
	}
	return s.account(ctx, s.pool, id)
}

// ValidCUIT checks the length and the check digit of an Argentine tax ID.
func ValidCUIT(s string) bool {
	if len(s) != 11 {
		return false
	}
	sum := 0
	for i, weight := range []int{5, 4, 3, 2, 7, 6, 5, 4, 3, 2, 1} {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		sum += int(s[i]-'0') * weight
	}
	return sum%11 == 0
}

// Entry is a line of an account statement.
type Entry struct {
	ID        int64       `json:"id"`
	Kind      string      `json:"kind"`
	Amount    money.Cents `json:"amount"`
	Detail    string      `json:"detail"`
	OrderID   *int64      `json:"order_id,omitempty"`
	DueAt     *time.Time  `json:"due_at,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
}

// Statement lists the entries of an account, newest first.
func (s *Service) Statement(ctx context.Context, actor Actor, accountID, before int64, limit int) ([]Entry, error) {
	if _, err := s.Account(ctx, actor, accountID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, amount, detail, order_id, due_at, created_at FROM account_entries
		WHERE account_id = $1 AND id < $2 ORDER BY id DESC LIMIT $3`, accountID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}

// RecordPayment registers money received from an account. Paying more than
// what is owed leaves a balance in favour of the customer.
func (s *Service) RecordPayment(ctx context.Context, actor Actor, req Request, accountID int64, amount money.Cents, detail string) (Reply, error) {
	if err := actor.require(Sales); err != nil {
		return Reply{}, err
	}
	detail = strings.TrimSpace(detail)
	if amount <= 0 {
		return Reply{}, invalid("amount", "must be greater than zero")
	}
	if detail == "" || len(detail) > 200 {
		return Reply{}, invalid("detail", "is required, up to 200 characters")
	}
	return s.Once(ctx, actor, req, 201, func(tx pgx.Tx) (any, error) {
		if _, err := s.lockAccount(ctx, tx, accountID); err != nil {
			return nil, err
		}
		if err := s.post(ctx, tx, accountID, "payment", -amount, detail, nil, nil); err != nil {
			return nil, err
		}
		err := s.emit(ctx, tx, "payment.received", map[string]any{"account_id": accountID, "amount": amount, "detail": detail})
		if err != nil {
			return nil, err
		}
		return s.account(ctx, tx, accountID)
	})
}

func (s *Service) post(ctx context.Context, tx pgx.Tx, accountID int64, kind string, amount money.Cents, detail string, orderID *int64, due *time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO account_entries (account_id, kind, amount, detail, order_id, due_at, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		accountID, kind, amount, detail, orderID, due, s.cfg.Now())
	return err
}
