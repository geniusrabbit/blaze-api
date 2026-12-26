package types

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/99designs/gqlgen/graphql"

	"github.com/geniusrabbit/blaze-api/pkg/money"
)

// MarshalMoneyAmount writes the amount as a decimal string.
func MarshalMoneyAmount(amount money.Amount) graphql.Marshaler {
	return graphql.WriterFunc(func(w io.Writer) {
		_, _ = io.WriteString(w, strconv.Quote(amount.String()))
	})
}

// UnmarshalMoneyAmount accepts a decimal string or a number whose exact text
// is known. A float64 is refused: it may be already rounded.
func UnmarshalMoneyAmount(v any) (money.Amount, error) {
	switch v := v.(type) {
	case string:
		return money.Parse(v)
	case json.Number:
		return money.Parse(v.String())
	case int:
		return money.Parse(strconv.Itoa(v))
	case int64:
		return money.Parse(strconv.FormatInt(v, 10))
	}
	return 0, fmt.Errorf("%w: use a string such as \"12.5\", not %T", money.ErrInvalidAmount, v)
}
