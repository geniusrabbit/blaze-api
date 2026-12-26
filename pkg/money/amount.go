// Package money provides an exact amount of money without floating point.
package money

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Scale is the number of units in one whole of a currency: an amount has 6
// digits after the point, enough for prices per megabyte or per minute.
const (
	Scale      = 1_000_000
	fracDigits = 6
)

var (
	// ErrInvalidAmount is returned for a value that is not an exact decimal.
	ErrInvalidAmount = errors.New("invalid amount of money")
	// ErrOverflow is returned if the result doesn't fit into the type.
	ErrOverflow = errors.New("the amount of money is out of range")
)

// Amount of money in millionths of the currency: 12.50 is 12_500_000.
//
// The database column is a BIGINT. JSON and GraphQL use a decimal string,
// "12.5", because JavaScript numbers lose precision. The currency is not a
// part of the amount: store it next to it.
type Amount int64

// Parse converts a decimal string such as "12.5" or "-0.000001". More than 6
// digits after the point are an error: the amount is never rounded silently.
func Parse(s string) (Amount, error) {
	digits, negative := strings.CutPrefix(s, "-")
	whole, frac, hasPoint := strings.Cut(digits, ".")
	if !isDigits(whole) || (hasPoint && !isDigits(frac)) {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, s)
	}
	if frac = strings.TrimRight(frac, "0"); len(frac) > fracDigits {
		return 0, fmt.Errorf("%w: %q has more than %d digits after the point", ErrInvalidAmount, s, fracDigits)
	}
	units := whole + frac + strings.Repeat("0", fracDigits-len(frac))
	if negative {
		units = "-" + units
	}
	value, err := strconv.ParseInt(units, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", ErrOverflow, s)
	}
	return Amount(value), nil
}

func isDigits(s string) bool {
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// String returns the shortest exact decimal: "12.5".
func (a Amount) String() string {
	var (
		sign  string
		units = uint64(a)
	)
	if a < 0 {
		sign, units = "-", -units // correct for the minimal value too
	}
	res := sign + strconv.FormatUint(units/Scale, 10)
	if frac := units % Scale; frac != 0 {
		res += "." + strings.TrimRight(fmt.Sprintf("%0*d", fracDigits, frac), "0")
	}
	return res
}

// Add returns a + b.
func (a Amount) Add(b Amount) (Amount, error) {
	sum := a + b
	if (b > 0 && sum < a) || (b < 0 && sum > a) {
		return 0, ErrOverflow
	}
	return sum, nil
}

// Sub returns a - b.
func (a Amount) Sub(b Amount) (Amount, error) {
	diff := a - b
	if (b > 0 && diff > a) || (b < 0 && diff < a) {
		return 0, ErrOverflow
	}
	return diff, nil
}

// Rounding of a division.
type Rounding int

const (
	// RoundDown to negative infinity.
	RoundDown Rounding = iota
	// RoundUp to positive infinity.
	RoundUp
	// RoundHalfEven to the nearest unit, a half to the even one.
	RoundHalfEven
)

// MulDiv returns a * num / den, rounded once at the end. For example, the
// price of the traffic is pricePerGB.MulDiv(bytes, 1e9, money.RoundHalfEven).
func (a Amount) MulDiv(num, den int64, rounding Rounding) (Amount, error) {
	if den == 0 {
		return 0, fmt.Errorf("%w: division by zero", ErrInvalidAmount)
	}
	product := new(big.Int).Mul(big.NewInt(int64(a)), big.NewInt(num))
	divisor := big.NewInt(den)
	if den < 0 {
		product.Neg(product)
		divisor.Neg(divisor)
	}
	// Euclidean division: the remainder is never negative, so the quotient is rounded down
	quotient, remainder := new(big.Int).DivMod(product, divisor, new(big.Int))
	up := false
	switch rounding {
	case RoundDown:
	case RoundUp:
		up = remainder.Sign() != 0
	case RoundHalfEven:
		half := remainder.Lsh(remainder, 1).Cmp(divisor)
		up = half > 0 || (half == 0 && quotient.Bit(0) == 1)
	default:
		return 0, fmt.Errorf("money: unknown rounding %d", rounding)
	}
	if up {
		quotient.Add(quotient, big.NewInt(1))
	}
	if !quotient.IsInt64() {
		return 0, ErrOverflow
	}
	return Amount(quotient.Int64()), nil
}

// MarshalJSON returns a decimal string.
func (a Amount) MarshalJSON() ([]byte, error) {
	return []byte(`"` + a.String() + `"`), nil
}

// UnmarshalJSON accepts a decimal string or a plain JSON number.
func (a *Amount) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	s := string(data)
	if len(data) > 0 && data[0] == '"' {
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
	}
	value, err := Parse(s)
	if err != nil {
		return err
	}
	*a = value
	return nil
}

// Value implements driver.Valuer: the number of units.
func (a Amount) Value() (driver.Value, error) {
	return int64(a), nil
}

// Scan implements sql.Scanner. The value is a number of units, not a decimal;
// a sum of BIGINT columns comes from Postgres as a NUMERIC string.
func (a *Amount) Scan(src any) error {
	switch v := src.(type) {
	case int64:
		*a = Amount(v)
		return nil
	case []byte:
		return a.scanString(string(v))
	case string:
		return a.scanString(v)
	}
	return fmt.Errorf("%w: can't scan %T", ErrInvalidAmount, src)
}

func (a *Amount) scanString(s string) error {
	units, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: can't scan %q", ErrInvalidAmount, s)
	}
	*a = Amount(units)
	return nil
}

// GormDataType returns the type of the column.
func (Amount) GormDataType() string {
	return "bigint"
}

// Limits of the type.
const (
	Max Amount = math.MaxInt64
	Min Amount = math.MinInt64
)
