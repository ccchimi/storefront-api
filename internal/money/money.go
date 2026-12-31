// Package money represents Argentine pesos as integer cents.
package money

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Cents is an amount in cents. In JSON it travels as a decimal string
// ("1234.50"), because a JSON number can lose precision in the client.
type Cents int64

// ErrFormat is returned for anything that isn't a plain two-decimal amount.
var ErrFormat = errors.New(`must be a decimal string like "1234.50"`)

// Parse reads amounts like "1234", "1234.5" and "1234.50". It never goes
// through a float.
func Parse(s string) (Cents, error) {
	whole, frac, hasFrac := strings.Cut(s, ".")
	if len(whole) == 0 || len(whole) > 15 || !digits(whole) {
		return 0, ErrFormat
	}
	if hasFrac && (len(frac) == 0 || len(frac) > 2 || !digits(frac)) {
		return 0, ErrFormat
	}
	n, err := strconv.ParseInt(whole+(frac + "00")[:2], 10, 64)
	if err != nil {
		return 0, ErrFormat
	}
	return Cents(n), nil
}

func digits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (c Cents) String() string {
	sign, v := "", int64(c)
	if v < 0 {
		sign, v = "-", -v
	}
	return fmt.Sprintf("%s%d.%02d", sign, v/100, v%100)
}

func (c Cents) MarshalJSON() ([]byte, error) { return json.Marshal(c.String()) }

func (c *Cents) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return ErrFormat
	}
	v, err := Parse(s)
	if err != nil {
		return err
	}
	*c = v
	return nil
}
