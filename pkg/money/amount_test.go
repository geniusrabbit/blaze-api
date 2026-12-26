package money

import (
	"encoding/json"
	"errors"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestParseAndString(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]struct {
		amount Amount
		text   string
	}{
		"0":                     {0, "0"},
		"-0":                    {0, "0"},
		"12.50":                 {12_500_000, "12.5"},
		"-0.000001":             {-1, "-0.000001"},
		"0.1":                   {100_000, "0.1"},
		"007":                   {7_000_000, "7"},
		"1.50000000":            {1_500_000, "1.5"},
		"9223372036854.775807":  {Max, "9223372036854.775807"},
		"-9223372036854.775808": {Min, "-9223372036854.775808"},
	} {
		got, err := Parse(in)
		if err != nil || got != want.amount || got.String() != want.text {
			t.Errorf("%q = %d (%s), err = %v; want %d (%s)", in, got, got, err, want.amount, want.text)
		}
	}
	for _, in := range []string{"", "-", ".", "1.", ".5", "+1", "1e3", " 1", "1,5", "--1", "1.-5", "0x10", "NaN", "0.0000001", "١"} {
		if got, err := Parse(in); !errors.Is(err, ErrInvalidAmount) {
			t.Errorf("%q = %d, err = %v; want ErrInvalidAmount", in, got, err)
		}
	}
	for _, in := range []string{"9223372036854.775808", "-9223372036854.775809", "99999999999999999999"} {
		if got, err := Parse(in); !errors.Is(err, ErrOverflow) {
			t.Errorf("%q = %d, err = %v; want ErrOverflow", in, got, err)
		}
	}
}

func TestArithmetic(t *testing.T) {
	t.Parallel()

	if got, err := Amount(5).Add(-7); err != nil || got != -2 {
		t.Errorf("5 + -7 = %d, %v", got, err)
	}
	if got, err := Amount(-1).Sub(Min); err != nil || got != Max {
		t.Errorf("-1 - min = %d, %v", got, err)
	}
	for name, calc := range map[string]func() (Amount, error){
		"max + 1":    func() (Amount, error) { return Max.Add(1) },
		"min + -1":   func() (Amount, error) { return Min.Add(-1) },
		"min - 1":    func() (Amount, error) { return Min.Sub(1) },
		"0 - min":    func() (Amount, error) { return Amount(0).Sub(Min) },
		"max * 2":    func() (Amount, error) { return Max.MulDiv(2, 1, RoundDown) },
		"max/1 up +": func() (Amount, error) { return Max.MulDiv(3, 2, RoundUp) },
	} {
		if got, err := calc(); !errors.Is(err, ErrOverflow) {
			t.Errorf("%s = %d, err = %v; want ErrOverflow", name, got, err)
		}
	}
}

func TestMulDiv(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		amount             Amount
		num, den           int64
		down, up, halfEven Amount
	}{
		{10, 1, 4, 2, 3, 2},     // 2.5
		{14, 1, 4, 3, 4, 4},     // 3.5
		{-10, 1, 4, -3, -2, -2}, // -2.5
		{10, 1, -4, -3, -2, -2},
		{10, 1, 3, 3, 4, 3},
		{12, 1, 4, 3, 3, 3},
		{Max, 1_000_000_007, 1_000_000_007, Max, Max, Max}, // the product needs more than 64 bits
	} {
		for rounding, want := range map[Rounding]Amount{RoundDown: tc.down, RoundUp: tc.up, RoundHalfEven: tc.halfEven} {
			if got, err := tc.amount.MulDiv(tc.num, tc.den, rounding); err != nil || got != want {
				t.Errorf("%d * %d / %d (%d) = %d, %v; want %d", tc.amount, tc.num, tc.den, rounding, got, err, want)
			}
		}
	}
	if _, err := Amount(1).MulDiv(1, 0, RoundDown); err == nil {
		t.Error("division by zero is accepted")
	}
}

func TestJSON(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal(map[string]Amount{"v": 12_500_000})
	if err != nil || string(data) != `{"v":"12.5"}` {
		t.Fatalf("json = %s, %v", data, err)
	}
	for _, in := range []string{`"12.5"`, `12.5`, `12.500`} {
		var got Amount
		if err := json.Unmarshal([]byte(in), &got); err != nil || got != 12_500_000 {
			t.Errorf("%s = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{`true`, `{}`, `1e2`, `""`} {
		var got Amount
		if err := json.Unmarshal([]byte(in), &got); err == nil {
			t.Errorf("%s = %d, want an error", in, got)
		}
	}
}

func TestDatabase(t *testing.T) {
	t.Parallel()

	type balance struct {
		ID    uint64
		Value Amount
		Limit *Amount
	}
	db, err := gorm.Open(sqlite.Open("file:money?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&balance{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&[]balance{{Value: 1_500_000}, {Value: -500_000}}).Error; err != nil {
		t.Fatal(err)
	}
	var (
		first balance
		sum   Amount
	)
	if err := db.First(&first).Error; err != nil || first.Value != 1_500_000 || first.Limit != nil {
		t.Errorf("row = %+v, %v", first, err)
	}
	if err := db.Model(&balance{}).Select("SUM(value)").Scan(&sum).Error; err != nil || sum != 1_000_000 {
		t.Errorf("sum = %d, %v", sum, err)
	}
	if err := sum.Scan([]byte("250")); err != nil || sum != 250 {
		t.Errorf("numeric = %d, %v", sum, err)
	}
	if err := sum.Scan(1.5); err == nil {
		t.Error("a float is accepted")
	}
}
