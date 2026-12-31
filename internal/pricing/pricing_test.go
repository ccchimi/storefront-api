package pricing

import (
	"slices"
	"testing"

	"github.com/ccchimi/storefront-api/internal/money"
)

func TestUnit(t *testing.T) {
	agreed := money.Cents(800)
	breaks := []Break{{MinCases: 10, DiscountBP: 300}, {MinCases: 50, DiscountBP: 1000}}
	for name, tc := range map[string]struct {
		terms Terms
		cases int
		want  money.Cents
		bp    int
	}{
		"public price":                      {Terms{Base: 1000}, 1, 1000, 0},
		"list discount":                     {Terms{Base: 1000, ListDiscountBP: 500}, 1, 950, 0},
		"negotiated replaces list discount": {Terms{Base: 1000, ListDiscountBP: 500, Negotiated: &agreed}, 1, 800, 0},
		"one case below the break":          {Terms{Base: 1000, Breaks: breaks}, 9, 1000, 0},
		"exactly at the break":              {Terms{Base: 1000, Breaks: breaks}, 10, 970, 300},
		"best break wins, no stacking":      {Terms{Base: 1000, Breaks: breaks}, 50, 900, 1000},
		"break on top of negotiated":        {Terms{Base: 1000, Negotiated: &agreed, Breaks: breaks}, 50, 720, 1000},
		"half a cent rounds up":             {Terms{Base: 50, ListDiscountBP: 100}, 1, 50, 0},
	} {
		if got, bp := tc.terms.Unit(tc.cases); got != tc.want || bp != tc.bp {
			t.Errorf("%s: got %d (%d bp), want %d (%d bp)", name, got, bp, tc.want, tc.bp)
		}
	}
}

func TestHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		check CreditCheck
		want  []string
	}{
		"exactly at the limit":      {CreditCheck{Limit: 100, Balance: 40, Committed: 30, Order: 30}, []string{}},
		"one cent over":             {CreditCheck{Limit: 100, Balance: 40, Committed: 30, Order: 31}, []string{"over_credit_limit"}},
		"overdue with credit left":  {CreditCheck{Limit: 100, Balance: 1, Overdue: 1, Order: 1}, []string{"overdue_balance"}},
		"money in favour adds room": {CreditCheck{Limit: 100, Balance: -50, Order: 150}, []string{}},
		"both reasons are reported": {CreditCheck{Limit: 10, Balance: 10, Overdue: 10, Order: 1}, []string{"overdue_balance", "over_credit_limit"}},
	} {
		if got := tc.check.Holds(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
