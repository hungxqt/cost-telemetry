// Package money provides exact decimal arithmetic for financial values.
//
// Financial amounts must never be represented as float32 or float64 (see
// docs/adr/0011-financial-numbers.md). Division and rounding always take an
// explicit scale and rounding mode; the package never relies on global
// precision settings. PostgreSQL NUMERIC values are exchanged as text, so no
// binary floating-point conversion happens at the database boundary either.
package money

import (
	"bytes"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/big"

	"github.com/shopspring/decimal"
)

// RoundingMode selects how a value is rounded to a given scale.
type RoundingMode int

const (
	// HalfEven rounds to the nearest value; ties go to the even digit (banker's rounding).
	HalfEven RoundingMode = iota + 1
	// HalfAwayFromZero rounds to the nearest value; ties go away from zero.
	HalfAwayFromZero
	// TowardZero discards digits beyond the scale.
	TowardZero
)

// MaxScale is the largest number of fractional digits accepted by Round and Div.
const MaxScale = 38

// ErrDivisionByZero is returned by Div when the divisor is zero.
var ErrDivisionByZero = errors.New("money: division by zero")

// Decimal is an exact, arbitrary-precision decimal number. The zero value is 0.
type Decimal struct {
	d decimal.Decimal
}

// Parse parses a decimal string such as "-1234.5678" or "1e-10".
func Parse(s string) (Decimal, error) {
	d, err := decimal.NewFromString(s)
	if err != nil {
		return Decimal{}, fmt.Errorf("money: parse %q: %w", s, err)
	}
	return Decimal{d: d}, nil
}

// FromInt returns the decimal value of an integer.
func FromInt(v int64) Decimal { return Decimal{d: decimal.NewFromInt(v)} }

// Sum returns the exact sum of values.
func Sum(values ...Decimal) Decimal {
	total := decimal.Zero
	for _, v := range values {
		total = total.Add(v.d)
	}
	return Decimal{d: total}
}

// Add returns a + b.
func (a Decimal) Add(b Decimal) Decimal { return Decimal{d: a.d.Add(b.d)} }

// Sub returns a - b.
func (a Decimal) Sub(b Decimal) Decimal { return Decimal{d: a.d.Sub(b.d)} }

// Mul returns a × b exactly.
func (a Decimal) Mul(b Decimal) Decimal { return Decimal{d: a.d.Mul(b.d)} }

// Neg returns -a.
func (a Decimal) Neg() Decimal { return Decimal{d: a.d.Neg()} }

// Cmp returns -1, 0 or +1 when a is less than, equal to or greater than b.
func (a Decimal) Cmp(b Decimal) int { return a.d.Cmp(b.d) }

// Equal reports whether a and b have the same value (1.50 equals 1.5).
func (a Decimal) Equal(b Decimal) bool { return a.d.Equal(b.d) }

// Sign returns -1, 0 or +1.
func (a Decimal) Sign() int { return a.d.Sign() }

// IsZero reports whether a is zero.
func (a Decimal) IsZero() bool { return a.d.IsZero() }

// Round rounds a to scale fractional digits. It panics when scale is outside
// [0, MaxScale] or mode is unknown, because both are programming errors.
func (a Decimal) Round(scale int32, mode RoundingMode) Decimal {
	mustScale(scale)
	switch mode {
	case HalfEven:
		return Decimal{d: a.d.RoundBank(scale)}
	case HalfAwayFromZero:
		return Decimal{d: a.d.Round(scale)}
	case TowardZero:
		return Decimal{d: a.d.Truncate(scale)}
	default:
		panic(fmt.Sprintf("money: unknown rounding mode %d", mode))
	}
}

// Div returns a ÷ b rounded to scale fractional digits using mode. The result
// is exact with respect to the chosen rounding: no intermediate value is
// truncated to a global precision.
func (a Decimal) Div(b Decimal, scale int32, mode RoundingMode) (Decimal, error) {
	mustScale(scale)
	if b.d.IsZero() {
		return Decimal{}, ErrDivisionByZero
	}
	// q is truncated toward zero at scale and a = b*q + r with |r| < |b|*10^-scale.
	q, r := a.d.QuoRem(b.d, scale)
	if r.IsZero() {
		return Decimal{d: q}, nil
	}
	switch mode {
	case TowardZero:
		return Decimal{d: q}, nil
	case HalfEven, HalfAwayFromZero:
	default:
		panic(fmt.Sprintf("money: unknown rounding mode %d", mode))
	}

	// Compare the discarded fraction r / (|b|*10^-scale) with one half.
	unit := b.d.Abs().Shift(-scale)
	c := r.Abs().Mul(decimal.NewFromInt(2)).Cmp(unit)
	away := c > 0 || (c == 0 && (mode == HalfAwayFromZero || lastDigitOdd(q, scale)))
	if !away {
		return Decimal{d: q}, nil
	}
	step := decimal.New(1, -scale)
	if a.d.Sign()*b.d.Sign() < 0 {
		step = step.Neg()
	}
	return Decimal{d: q.Add(step)}, nil
}

func lastDigitOdd(q decimal.Decimal, scale int32) bool {
	n := q.Shift(scale).BigInt()
	return new(big.Int).Abs(n).Bit(0) == 1
}

func mustScale(scale int32) {
	if scale < 0 || scale > MaxScale {
		panic(fmt.Sprintf("money: scale %d outside [0, %d]", scale, MaxScale))
	}
}

// String returns the exact value without exponent, for example "-1234.5678".
func (a Decimal) String() string { return a.d.String() }

// StringFixed rounds a to scale digits with mode and formats it with exactly
// scale fractional digits, for example "12.50".
func (a Decimal) StringFixed(scale int32, mode RoundingMode) string {
	return a.Round(scale, mode).d.StringFixed(scale)
}

// MarshalJSON encodes the value as a JSON string so that clients never parse
// it as a binary floating-point number.
func (a Decimal) MarshalJSON() ([]byte, error) {
	return []byte(`"` + a.d.String() + `"`), nil
}

// UnmarshalJSON accepts a JSON string ("12.5") or a JSON number literal (12.5).
// Number literals are parsed from their text, never through float64.
func (a *Decimal) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return errors.New("money: null is not a valid Decimal")
	}
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		b = b[1 : len(b)-1]
	}
	d, err := Parse(string(b))
	if err != nil {
		return err
	}
	*a = d
	return nil
}

// Scan implements sql.Scanner. NUMERIC arrives as text; float64 sources are
// rejected on purpose because they may already have lost precision.
func (a *Decimal) Scan(src any) error {
	switch v := src.(type) {
	case string:
		d, err := Parse(v)
		if err != nil {
			return err
		}
		*a = d
		return nil
	case []byte:
		d, err := Parse(string(v))
		if err != nil {
			return err
		}
		*a = d
		return nil
	case int64:
		*a = FromInt(v)
		return nil
	case nil:
		return errors.New("money: cannot scan NULL into Decimal")
	default:
		return fmt.Errorf("money: cannot scan %T into Decimal", src)
	}
}

// Value implements driver.Valuer by sending the exact decimal text.
func (a Decimal) Value() (driver.Value, error) { return a.d.String(), nil }
