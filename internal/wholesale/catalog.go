package wholesale

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ccchimi/storefront-api/internal/money"
	"github.com/ccchimi/storefront-api/internal/pricing"
)

// Item is a product as one customer sees it.
type Item struct {
	SKU       string          `json:"sku"`
	Name      string          `json:"name"`
	Category  string          `json:"category"`
	PackSize  int             `json:"pack_size"`
	UnitPrice money.Cents     `json:"unit_price"`
	CasePrice money.Cents     `json:"case_price"`
	Breaks    []pricing.Break `json:"volume_discounts"`
	Available int             `json:"available_cases"`

	terms pricing.Terms
}

const itemQuery = `
	SELECT p.sku, p.name, p.category, p.pack_size, p.on_hand - p.reserved, p.price, n.price, pl.discount_bp,
	       coalesce((SELECT json_agg(json_build_object('min_cases', min_cases, 'discount_bp', discount_bp) ORDER BY min_cases)
	                 FROM price_breaks b WHERE b.sku = p.sku), '[]')
	FROM products p
	JOIN accounts a ON a.id = $1
	JOIN price_lists pl ON pl.code = a.price_list
	LEFT JOIN negotiated_prices n ON n.price_list = a.price_list AND n.sku = p.sku`

func scanItem(row pgx.CollectableRow) (Item, error) {
	var i Item
	err := row.Scan(&i.SKU, &i.Name, &i.Category, &i.PackSize, &i.Available, &i.terms.Base, &i.terms.Negotiated, &i.terms.ListDiscountBP, &i.Breaks)
	i.terms.Breaks = i.Breaks
	i.UnitPrice = i.terms.CustomerPrice()
	i.CasePrice = i.UnitPrice * money.Cents(i.PackSize)
	return i, err
}

func items(ctx context.Context, q querier, accountID int64, skus []string) (map[string]Item, error) {
	rows, err := q.Query(ctx, itemQuery+` WHERE p.sku = ANY($2)`, accountID, skus)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanItem)
	bySKU := make(map[string]Item, len(list))
	for _, i := range list {
		bySKU[i.SKU] = i
	}
	return bySKU, err
}

// lockProducts takes the rows in SKU order, whatever order the caller has.
// NO KEY UPDATE lets other transactions insert rows that reference the product;
// with a plain FOR UPDATE, their foreign key checks could deadlock with this.
func lockProducts(ctx context.Context, tx pgx.Tx, skus []string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM products WHERE sku = ANY($1) ORDER BY sku FOR NO KEY UPDATE`, skus)
	return err
}

// Catalog lists products with the prices of an account. Staff choose the
// account; a buyer always gets their own.
func (s *Service) Catalog(ctx context.Context, actor Actor, accountID int64, search, after string, limit int64) ([]Item, error) {
	accountID, err := s.resolveAccount(ctx, actor, accountID)
	if err != nil {
		return nil, err
	}
	pattern := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(search) + "%"
	rows, err := s.pool.Query(ctx, itemQuery+`
		WHERE p.sku > $2 AND (p.name ILIKE $3 OR p.sku ILIKE $3 OR p.category ILIKE $3) ORDER BY p.sku LIMIT $4`,
		accountID, after, pattern, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanItem)
}

func (s *Service) resolveAccount(ctx context.Context, actor Actor, requested int64) (int64, error) {
	if actor.Role == Buyer {
		if requested != 0 && !actor.canSee(requested) {
			return 0, fail(NotFound, "account_not_found", "The account doesn't exist")
		}
		return *actor.AccountID, nil
	}
	if err := actor.require(Sales); err != nil {
		return 0, err
	}
	if requested == 0 {
		return 0, invalid("account_id", "is required for staff")
	}
	_, err := s.account(ctx, s.pool, requested)
	return requested, err
}

// SetNegotiatedPrice agrees a price for a product in a price list. Orders
// already submitted keep the price they were placed with.
func (s *Service) SetNegotiatedPrice(ctx context.Context, actor Actor, list, sku string, price money.Cents) error {
	if err := actor.require(); err != nil {
		return err
	}
	if price < 1 || price > 100_000_000 {
		return invalid("price", "must be between 0.01 and 1000000.00")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO negotiated_prices VALUES ($1, $2, $3) ON CONFLICT (price_list, sku) DO UPDATE SET price = excluded.price`, list, sku, price)
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) && pg.Code == "23503" {
		return fail(NotFound, "not_found", "The price list or the product doesn't exist")
	}
	return err
}

// Quantity is a number of cases of a product.
type Quantity struct {
	SKU   string `json:"sku"`
	Cases int    `json:"cases"`
}

func checkQuantities(lines []Quantity) error {
	if len(lines) == 0 || len(lines) > 100 {
		return invalid("lines", "must have between 1 and 100 products")
	}
	seen := map[string]bool{}
	for i, l := range lines {
		if l.Cases < 1 || l.Cases > 10_000 {
			return invalid(fmt.Sprintf("lines[%d].cases", i), "must be between 1 and 10000")
		}
		if seen[l.SKU] {
			return invalid(fmt.Sprintf("lines[%d].sku", i), "is repeated")
		}
		seen[l.SKU] = true
	}
	return nil
}

func skusOf(lines []Quantity) []string {
	skus := make([]string, len(lines))
	for i, l := range lines {
		skus[i] = l.SKU
	}
	slices.Sort(skus)
	return skus
}

// Stock is the warehouse's view of a product, in cases.
type Stock struct {
	SKU       string `json:"sku"`
	Name      string `json:"name"`
	OnHand    int    `json:"on_hand"`
	Reserved  int    `json:"reserved"`
	Available int    `json:"available"`
}

const stockQuery = `SELECT sku, name, on_hand, reserved, on_hand - reserved FROM products`

// Stock lists the stock of every product.
func (s *Service) Stock(ctx context.Context, actor Actor) ([]Stock, error) {
	if err := actor.require(Warehouse, Sales); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, stockQuery+` ORDER BY sku`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Stock])
}

// Receive adds goods that arrived from a supplier.
func (s *Service) Receive(ctx context.Context, actor Actor, req Request, detail string, lines []Quantity) (Reply, error) {
	if err := actor.require(Warehouse); err != nil {
		return Reply{}, err
	}
	if err := checkQuantities(lines); err != nil {
		return Reply{}, err
	}
	detail = strings.TrimSpace(detail)
	if detail == "" || len(detail) > 200 {
		return Reply{}, invalid("detail", "is required, up to 200 characters")
	}
	return s.Once(ctx, actor, req, 201, func(tx pgx.Tx) (any, error) {
		skus := skusOf(lines)
		if err := lockProducts(ctx, tx, skus); err != nil {
			return nil, err
		}
		for _, l := range lines {
			found, err := s.moveStock(ctx, tx, actor, l.SKU, l.Cases, 0, "receipt", detail)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fail(Unprocessable, "unknown_product", "There is no product %q", l.SKU)
			}
		}
		rows, err := tx.Query(ctx, stockQuery+` WHERE sku = ANY($1) ORDER BY sku`, skus)
		if err != nil {
			return nil, err
		}
		stock, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Stock])
		return map[string]any{"items": stock}, err
	})
}

// moveStock changes what's on the shelf and leaves a record of why.
func (s *Service) moveStock(ctx context.Context, tx pgx.Tx, actor Actor, sku string, onHand, reserved int, reason, detail string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE products SET on_hand = on_hand + $2, reserved = reserved + $3 WHERE sku = $1`, sku, onHand, reserved)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO stock_movements (sku, cases, reason, detail, user_id, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		sku, onHand, reason, detail, actor.ID, s.cfg.Now())
	return true, err
}
