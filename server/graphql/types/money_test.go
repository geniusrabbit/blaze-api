package types

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/geniusrabbit/blaze-api/pkg/money"
)

func TestMoneyAmount(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	MarshalMoneyAmount(-12_500_000).MarshalGQL(&out)
	if out.String() != `"-12.5"` {
		t.Errorf("marshal = %s", out.String())
	}
	for _, in := range []any{"12", json.Number("12.0"), 12, int64(12)} {
		if got, err := UnmarshalMoneyAmount(in); err != nil || got != 12_000_000 {
			t.Errorf("%T(%v) = %d, %v", in, in, got, err)
		}
	}
	for _, in := range []any{12.5, true, nil, "12,5"} {
		if got, err := UnmarshalMoneyAmount(in); !errors.Is(err, money.ErrInvalidAmount) {
			t.Errorf("%T(%v) = %d, %v; want ErrInvalidAmount", in, in, got, err)
		}
	}
}
