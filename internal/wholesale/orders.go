package wholesale

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ccchimi/storefront-api/internal/money"
	"github.com/ccchimi/storefront-api/internal/pricing"
)

// Status is where an order is in its life.
type Status string

const (
	Draft            Status = "draft"
	PendingApproval  Status = "pending_approval"
	Approved         Status = "approved"
	PartiallyShipped Status = "partially_shipped"
	Completed        Status = "completed"
	Rejected         Status = "rejected"
	Cancelled        Status = "cancelled"
)

// Order is a customer's order. Prices in a draft are today's; they freeze
// when the order is submitted.
type Order struct {
	ID           int64       `json:"id"`
	AccountID    int64       `json:"account_id"`
	Status       Status      `json:"status"`
	Reference    string      `json:"reference"`
	Holds        []string    `json:"holds"`
	DecisionNote string      `json:"decision_note"`
	CreatedAt    time.Time   `json:"created_at"`
	SubmittedAt  *time.Time  `json:"submitted_at"`
	Total        money.Cents `json:"total"`
	Lines        []Line      `json:"lines"`
}

// Line is a product in an order. Quantities are whole cases.
type Line struct {
	SKU        string      `json:"sku"`
	Name       string      `json:"name"`
	Cases      int         `json:"cases"`
	PackSize   int         `json:"pack_size"`
	UnitPrice  money.Cents `json:"unit_price"`
	DiscountBP int         `json:"discount_bp"`
	Subtotal   money.Cents `json:"subtotal"`
	Shipped    int         `json:"shipped"`
	Dropped    int         `json:"dropped"`
	Returned   int         `json:"returned"`
}

func (l Line) pending() int { return l.Cases - l.Shipped - l.Dropped }

func (l Line) amount(cases int) money.Cents {
	return l.UnitPrice * money.Cents(cases) * money.Cents(l.PackSize)
}

func notFoundOrder() error { return fail(NotFound, "order_not_found", "The order doesn't exist") }

func wrongStatus(o Order, action string) error {
	return fail(Conflict, "invalid_status", "An order that is %s can't be %s", strings.ReplaceAll(string(o.Status), "_", " "), action)
}

// load reads an order with its lines. lock keeps the row until the end of the
// transaction, which is what makes two operations on one order take turns.
func (s *Service) load(ctx context.Context, q querier, actor Actor, id int64, lock bool) (Order, error) {
	sql := `SELECT id, account_id, status, reference, holds, decision_note, created_at, submitted_at FROM orders WHERE id = $1`
	if lock {
		sql += ` FOR NO KEY UPDATE`
	}
	var o Order
	err := q.QueryRow(ctx, sql, id).
		Scan(&o.ID, &o.AccountID, &o.Status, &o.Reference, &o.Holds, &o.DecisionNote, &o.CreatedAt, &o.SubmittedAt)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !actor.canSee(o.AccountID)) {
		return Order{}, notFoundOrder()
	}
	if err != nil {
		return Order{}, err
	}
	rows, err := q.Query(ctx, `
		SELECT sku, coalesce(name, ''), cases, coalesce(pack_size, 0), coalesce(unit_price, 0), coalesce(discount_bp, 0), 0::bigint, shipped, dropped, returned
		FROM order_lines WHERE order_id = $1 ORDER BY sku`, id)
	if err != nil {
		return Order{}, err
	}
	if o.Lines, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Line]); err != nil {
		return Order{}, err
	}
	if o.SubmittedAt == nil {
		if _, err := s.price(ctx, q, &o); err != nil {
			return Order{}, err
		}
	}
	o.sum()
	return o, nil
}

func (o *Order) sum() {
	o.Total = 0
	for i := range o.Lines {
		l := &o.Lines[i]
		l.Subtotal = l.amount(l.Cases)
		o.Total += l.Subtotal
	}
}

// price fills the lines with current names and prices.
func (s *Service) price(ctx context.Context, q querier, o *Order) (map[string]Item, error) {
	skus := make([]string, len(o.Lines))
	for i, l := range o.Lines {
		skus[i] = l.SKU
	}
	products, err := items(ctx, q, o.AccountID, skus)
	if err != nil {
		return nil, err
	}
	for i := range o.Lines {
		l := &o.Lines[i]
		p := products[l.SKU]
		l.Name, l.PackSize = p.Name, p.PackSize
		l.UnitPrice, l.DiscountBP = p.terms.Unit(l.Cases)
	}
	return products, nil
}

// Order returns one order.
func (s *Service) Order(ctx context.Context, actor Actor, id int64) (Order, error) {
	return s.load(ctx, s.pool, actor, id, false)
}

// OrderSummary is an order in a list. Drafts have no total yet.
type OrderSummary struct {
	ID          int64        `json:"id"`
	AccountID   int64        `json:"account_id"`
	Account     string       `json:"account"`
	Status      Status       `json:"status"`
	Reference   string       `json:"reference"`
	Holds       []string     `json:"holds"`
	CreatedAt   time.Time    `json:"created_at"`
	SubmittedAt *time.Time   `json:"submitted_at"`
	Total       *money.Cents `json:"total"`
}

// Orders lists orders, newest first. Buyers see only their account's.
func (s *Service) Orders(ctx context.Context, actor Actor, status Status, before int64, limit int) ([]OrderSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.account_id, a.name, o.status, o.reference, o.holds, o.created_at, o.submitted_at,
		       (SELECT sum(l.unit_price * l.cases * l.pack_size)::bigint FROM order_lines l WHERE l.order_id = o.id)
		FROM orders o JOIN accounts a ON a.id = o.account_id
		WHERE o.id < $1 AND ($2::bigint IS NULL OR o.account_id = $2) AND ($3 = '' OR o.status = $3)
		ORDER BY o.id DESC LIMIT $4`, before, actor.AccountID, string(status), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OrderSummary])
}

// CreateOrder opens a draft. A draft reserves nothing.
func (s *Service) CreateOrder(ctx context.Context, actor Actor, req Request, accountID int64, reference string, lines []Quantity) (Reply, error) {
	if err := checkQuantities(lines); err != nil {
		return Reply{}, err
	}
	reference = strings.TrimSpace(reference)
	if len(reference) > 100 {
		return Reply{}, invalid("reference", "must have up to 100 characters")
	}
	accountID, err := s.resolveAccount(ctx, actor, accountID)
	if err != nil {
		return Reply{}, err
	}
	return s.Once(ctx, actor, req, 201, func(tx pgx.Tx) (any, error) {
		var id int64
		err := tx.QueryRow(ctx, `
			INSERT INTO orders (account_id, created_by, status, reference, created_at) VALUES ($1, $2, 'draft', $3, $4) RETURNING id`,
			accountID, actor.ID, reference, s.cfg.Now()).Scan(&id)
		if err != nil {
			return nil, err
		}
		if err := setLines(ctx, tx, id, lines); err != nil {
			return nil, err
		}
		return s.load(ctx, tx, actor, id, false)
	})
}

// ReplaceLines swaps the whole content of a draft.
func (s *Service) ReplaceLines(ctx context.Context, actor Actor, id int64, lines []Quantity) (Order, error) {
	if err := actor.require(Buyer, Sales); err != nil {
		return Order{}, err
	}
	if err := checkQuantities(lines); err != nil {
		return Order{}, err
	}
	var out Order
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if o.Status != Draft {
			return wrongStatus(o, "edited")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM order_lines WHERE order_id = $1`, id); err != nil {
			return err
		}
		if err := setLines(ctx, tx, id, lines); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, actor, id, false)
		return err
	})
	return out, err
}

func setLines(ctx context.Context, tx pgx.Tx, id int64, lines []Quantity) error {
	for i, l := range lines {
		tag, err := tx.Exec(ctx, `INSERT INTO order_lines (order_id, sku, cases) SELECT $1, sku, $3 FROM products WHERE sku = $2`, id, l.SKU, l.Cases)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return invalid(fmt.Sprintf("lines[%d].sku", i), "doesn't exist")
		}
	}
	return nil
}

// Shortage is a product without enough free stock.
type Shortage struct {
	SKU       string `json:"sku"`
	Requested int    `json:"requested"`
	Available int    `json:"available"`
}

// Submit turns a draft into a firm order: it freezes prices, reserves stock
// and decides whether credit is enough or somebody has to approve it.
// expected, if given, is the total the buyer saw; a different one is refused.
func (s *Service) Submit(ctx context.Context, actor Actor, id int64, expected *money.Cents) (Order, error) {
	if err := actor.require(Buyer, Sales); err != nil {
		return Order{}, err
	}
	var out Order
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if o.Status != Draft {
			return wrongStatus(o, "submitted")
		}
		account, err := s.lockAccount(ctx, tx, o.AccountID)
		if err != nil {
			return err
		}
		if account.Suspended {
			return fail(Unprocessable, "account_suspended", "The account is suspended and can't place orders")
		}
		if err := lockProducts(ctx, tx, o.skus()); err != nil {
			return err
		}
		products, err := s.price(ctx, tx, &o)
		if err != nil {
			return err
		}
		o.sum()

		var short []Shortage
		for _, l := range o.Lines {
			if free := products[l.SKU].Available; free < l.Cases {
				short = append(short, Shortage{l.SKU, l.Cases, free})
			}
		}
		if len(short) > 0 {
			e := fail(Conflict, "insufficient_stock", "There isn't enough stock for %d of the products", len(short))
			e.Details = short
			return e
		}
		if expected != nil && *expected != o.Total {
			e := fail(Conflict, "price_changed", "The total is now %s", o.Total)
			e.Details = map[string]money.Cents{"expected": *expected, "current": o.Total}
			return e
		}

		holds := pricing.CreditCheck{Limit: account.CreditLimit, Balance: account.Balance, Overdue: account.Overdue,
			Committed: account.Committed, Order: o.Total}.Holds()
		status := Approved
		if len(holds) > 0 {
			status = PendingApproval
		}
		for _, l := range o.Lines {
			if _, err := tx.Exec(ctx, `UPDATE products SET reserved = reserved + $2 WHERE sku = $1`, l.SKU, l.Cases); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE order_lines SET name = $3, pack_size = $4, unit_price = $5, discount_bp = $6 WHERE order_id = $1 AND sku = $2`,
				id, l.SKU, l.Name, l.PackSize, l.UnitPrice, l.DiscountBP)
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE orders SET status = $2, holds = $3, submitted_at = $4 WHERE id = $1`, id, status, holds, s.cfg.Now())
		if err != nil {
			return err
		}
		out, err = s.finish(ctx, tx, actor, id, "order.submitted")
		return err
	})
	return out, err
}

func (o Order) skus() []string {
	skus := make([]string, len(o.Lines))
	for i, l := range o.Lines {
		skus[i] = l.SKU
	}
	return skus
}

// finish reads the order back and records what happened to it.
func (s *Service) finish(ctx context.Context, tx pgx.Tx, actor Actor, id int64, event string) (Order, error) {
	o, err := s.load(ctx, tx, actor, id, false)
	if err != nil {
		return o, err
	}
	return o, s.emit(ctx, tx, event, o)
}

// Decide approves or rejects an order held for credit reasons.
func (s *Service) Decide(ctx context.Context, actor Actor, id int64, approve bool, note string) (Order, error) {
	if err := actor.require(Sales); err != nil {
		return Order{}, err
	}
	note = strings.TrimSpace(note)
	if note == "" || len(note) > 500 {
		return Order{}, invalid("note", "is required, up to 500 characters")
	}
	var out Order
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if o.Status != PendingApproval {
			return wrongStatus(o, "approved or rejected")
		}
		// Approving raises what the account has committed, so it takes its turn too.
		if _, err := s.lockAccount(ctx, tx, o.AccountID); err != nil {
			return err
		}
		status, event := Approved, "order.approved"
		if !approve {
			status, event = Rejected, "order.rejected"
			if err := release(ctx, tx, o); err != nil {
				return err
			}
		}
		if err := s.setStatus(ctx, tx, id, status, &actor.ID, note); err != nil {
			return err
		}
		out, err = s.finish(ctx, tx, actor, id, event)
		return err
	})
	return out, err
}

func (s *Service) setStatus(ctx context.Context, tx pgx.Tx, id int64, status Status, by *int64, note string) error {
	_, err := tx.Exec(ctx, `UPDATE orders SET status = $2, decided_by = coalesce($3, decided_by), decision_note = CASE WHEN $4 = '' THEN decision_note ELSE $4 END WHERE id = $1`,
		id, status, by, note)
	return err
}

// release frees what the order still had reserved and marks it as dropped.
func release(ctx context.Context, tx pgx.Tx, o Order) error {
	if o.Status == Draft {
		return nil
	}
	if err := lockProducts(ctx, tx, o.skus()); err != nil {
		return err
	}
	for _, l := range o.Lines {
		if _, err := tx.Exec(ctx, `UPDATE products SET reserved = reserved - $2 WHERE sku = $1`, l.SKU, l.pending()); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE order_lines SET dropped = cases - shipped WHERE order_id = $1`, o.ID)
	return err
}

// Cancel drops an order that hasn't started shipping.
func (s *Service) Cancel(ctx context.Context, actor Actor, id int64) (Order, error) {
	if err := actor.require(Buyer, Sales); err != nil {
		return Order{}, err
	}
	var out Order
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if o.Status != Draft && o.Status != PendingApproval && o.Status != Approved {
			return wrongStatus(o, "cancelled")
		}
		if err := release(ctx, tx, o); err != nil {
			return err
		}
		if err := s.setStatus(ctx, tx, id, Cancelled, nil, ""); err != nil {
			return err
		}
		out, err = s.finish(ctx, tx, actor, id, "order.cancelled")
		return err
	})
	return out, err
}

// expire cancels an order that waited too long for approval.
func (s *Service) expire(ctx context.Context, id int64) error {
	system := Actor{Role: Admin}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		o, err := s.load(ctx, tx, system, id, true)
		if err != nil || o.Status != PendingApproval { // someone decided it meanwhile
			return err
		}
		if err := release(ctx, tx, o); err != nil {
			return err
		}
		if err := s.setStatus(ctx, tx, id, Cancelled, nil, "Approval window expired"); err != nil {
			return err
		}
		_, err = s.finish(ctx, tx, system, id, "order.expired")
		return err
	})
}

// CloseOrder gives up on whatever a partially shipped order has left.
func (s *Service) CloseOrder(ctx context.Context, actor Actor, id int64) (Order, error) {
	if err := actor.require(Sales); err != nil {
		return Order{}, err
	}
	var out Order
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if o.Status != PartiallyShipped {
			return wrongStatus(o, "closed")
		}
		if err := release(ctx, tx, o); err != nil {
			return err
		}
		if err := s.setStatus(ctx, tx, id, Completed, nil, ""); err != nil {
			return err
		}
		out, err = s.finish(ctx, tx, actor, id, "order.completed")
		return err
	})
	return out, err
}

// Shipment is a delivery, which is also what gets charged.
type Shipment struct {
	ID        int64       `json:"id"`
	OrderID   int64       `json:"order_id"`
	Amount    money.Cents `json:"amount"`
	DueAt     time.Time   `json:"due_at"`
	CreatedAt time.Time   `json:"created_at"`
	Lines     []Quantity  `json:"lines"`
	Status    Status      `json:"order_status"`
}

// Ship delivers all or part of an order. The customer is charged for what
// leaves the warehouse, never for what is still pending.
func (s *Service) Ship(ctx context.Context, actor Actor, req Request, id int64, lines []Quantity) (Reply, error) {
	if err := actor.require(Warehouse); err != nil {
		return Reply{}, err
	}
	if err := checkQuantities(lines); err != nil {
		return Reply{}, err
	}
	return s.Once(ctx, actor, req, 201, func(tx pgx.Tx) (any, error) {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return nil, err
		}
		if o.Status != Approved && o.Status != PartiallyShipped {
			return nil, wrongStatus(o, "shipped")
		}
		account, err := s.lockAccount(ctx, tx, o.AccountID)
		if err != nil {
			return nil, err
		}
		if err := lockProducts(ctx, tx, skusOf(lines)); err != nil {
			return nil, err
		}

		sh := Shipment{OrderID: id, Lines: lines, CreatedAt: s.cfg.Now(), Status: Completed}
		sh.DueAt = sh.CreatedAt.AddDate(0, 0, account.PaymentDays)
		left := 0
		for _, l := range o.Lines {
			left += l.pending()
		}
		for i, q := range lines {
			l, ok := o.line(q.SKU)
			if !ok || q.Cases > l.pending() {
				return nil, invalid(fmt.Sprintf("lines[%d]", i), fmt.Sprintf("the order has %d cases of this product left to ship", l.pending()))
			}
			sh.Amount += l.amount(q.Cases)
			left -= q.Cases
		}
		if left > 0 {
			sh.Status = PartiallyShipped
		}

		err = tx.QueryRow(ctx, `INSERT INTO shipments (order_id, created_by, amount, created_at) VALUES ($1, $2, $3, $4) RETURNING id`,
			id, actor.ID, sh.Amount, sh.CreatedAt).Scan(&sh.ID)
		if err != nil {
			return nil, err
		}
		detail := fmt.Sprintf("Shipment %d, order %d", sh.ID, id)
		for _, q := range lines {
			if _, err := tx.Exec(ctx, `INSERT INTO shipment_lines VALUES ($1, $2, $3)`, sh.ID, q.SKU, q.Cases); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `UPDATE order_lines SET shipped = shipped + $3 WHERE order_id = $1 AND sku = $2`, id, q.SKU, q.Cases); err != nil {
				return nil, err
			}
			if _, err := s.moveStock(ctx, tx, actor, q.SKU, -q.Cases, -q.Cases, "shipment", detail); err != nil {
				return nil, err
			}
		}
		if err := s.post(ctx, tx, o.AccountID, "charge", sh.Amount, detail, &id, &sh.DueAt); err != nil {
			return nil, err
		}
		if err := s.setStatus(ctx, tx, id, sh.Status, nil, ""); err != nil {
			return nil, err
		}
		return sh, s.emit(ctx, tx, "order.shipped", sh)
	})
}

func (o Order) line(sku string) (Line, bool) {
	for _, l := range o.Lines {
		if l.SKU == sku {
			return l, true
		}
	}
	return Line{}, false
}

// Credit is the result of taking goods back.
type Credit struct {
	OrderID int64       `json:"order_id"`
	Amount  money.Cents `json:"amount"`
	Lines   []Quantity  `json:"lines"`
	Restock bool        `json:"restock"`
}

// Return takes back delivered cases and credits them at the price they were
// sold. Damaged goods are credited without going back on the shelf.
func (s *Service) Return(ctx context.Context, actor Actor, req Request, id int64, reason string, restock bool, lines []Quantity) (Reply, error) {
	if err := actor.require(Warehouse); err != nil {
		return Reply{}, err
	}
	if err := checkQuantities(lines); err != nil {
		return Reply{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 200 {
		return Reply{}, invalid("reason", "is required, up to 200 characters")
	}
	return s.Once(ctx, actor, req, 201, func(tx pgx.Tx) (any, error) {
		o, err := s.load(ctx, tx, actor, id, true)
		if err != nil {
			return nil, err
		}
		if _, err := s.lockAccount(ctx, tx, o.AccountID); err != nil {
			return nil, err
		}
		if err := lockProducts(ctx, tx, skusOf(lines)); err != nil {
			return nil, err
		}
		c := Credit{OrderID: id, Lines: lines, Restock: restock}
		detail := fmt.Sprintf("Return, order %d: %s", id, reason)
		for i, q := range lines {
			l, _ := o.line(q.SKU)
			if q.Cases > l.Shipped-l.Returned {
				return nil, invalid(fmt.Sprintf("lines[%d]", i), fmt.Sprintf("only %d cases of this product can be returned", l.Shipped-l.Returned))
			}
			c.Amount += l.amount(q.Cases)
			if _, err := tx.Exec(ctx, `UPDATE order_lines SET returned = returned + $3 WHERE order_id = $1 AND sku = $2`, id, q.SKU, q.Cases); err != nil {
				return nil, err
			}
			if restock {
				if _, err := s.moveStock(ctx, tx, actor, q.SKU, q.Cases, 0, "return", detail); err != nil {
					return nil, err
				}
			}
		}
		if err := s.post(ctx, tx, o.AccountID, "credit", -c.Amount, detail, &id, nil); err != nil {
			return nil, err
		}
		return c, s.emit(ctx, tx, "order.returned", c)
	})
}
