// Package pricing works out what a given customer pays for a product.
package pricing

import "github.com/ccchimi/storefront-api/internal/money"

// Basis points: 10,000 is 100%.
const whole = 10_000

// Break is a volume discount that applies from MinCases upwards.
type Break struct {
	MinCases   int `json:"min_cases"`
	DiscountBP int `json:"discount_bp"`
}

// Terms is everything that affects the unit price for one customer.
type Terms struct {
	Base           money.Cents  // public unit price
	Negotiated     *money.Cents // price agreed for this product in the customer's list
	ListDiscountBP int          // general discount of the customer's list
	Breaks         []Break
}

// CustomerPrice is the unit price before volume discounts. A negotiated
// price replaces the list discount instead of stacking with it: otherwise a
// "special price" would quietly get even lower whenever the list changed.
func (t Terms) CustomerPrice() money.Cents {
	if t.Negotiated != nil {
		return *t.Negotiated
	}
	return discount(t.Base, t.ListDiscountBP)
}

// Unit returns the final unit price for a quantity and the volume discount
// that was applied. Breaks don't add up: the best one that applies wins.
func (t Terms) Unit(cases int) (money.Cents, int) {
	best := 0
	for _, b := range t.Breaks {
		if cases >= b.MinCases && b.DiscountBP > best {
			best = b.DiscountBP
		}
	}
	return discount(t.CustomerPrice(), best), best
}

// discount rounds half up to the cent. Rounding happens on the unit price, so
// quantity * unit always matches the line total, even in partial deliveries.
func discount(c money.Cents, bp int) money.Cents {
	return (c*money.Cents(whole-bp) + whole/2) / whole
}

// CreditCheck is the position of an account at the moment it places an order.
type CreditCheck struct {
	Limit     money.Cents
	Balance   money.Cents // delivered and unpaid
	Overdue   money.Cents
	Committed money.Cents // approved and not delivered yet
	Order     money.Cents
}

// Holds lists why an order needs a person to approve it. Empty means it can
// go straight to the warehouse.
func (c CreditCheck) Holds() []string {
	holds := []string{}
	if c.Overdue > 0 {
		holds = append(holds, "overdue_balance")
	}
	if c.Balance+c.Committed+c.Order > c.Limit {
		holds = append(holds, "over_credit_limit")
	}
	return holds
}
