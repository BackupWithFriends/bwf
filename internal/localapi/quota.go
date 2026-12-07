package localapi

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// MaxQuota is the largest quota, 2^53-1 bytes: the largest integer that
// every JSON implementation represents exactly.
const MaxQuota = 1<<53 - 1

// quotaUnits maps a lowercase unit to its multiplier. Decision (contracts
// §11.3, DECISIONS.md): single-letter and "B" units are decimal (SI),
// because that is how disks are sold and labelled, so "500G" matches the
// label on a 500 GB disk. Only the explicit "iB" units are binary.
var quotaUnits = map[string]int64{
	"": 1, "b": 1,
	"k": 1e3, "kb": 1e3,
	"m": 1e6, "mb": 1e6,
	"g": 1e9, "gb": 1e9,
	"t": 1e12, "tb": 1e12,
	"p": 1e15, "pb": 1e15,
	"kib": 1 << 10,
	"mib": 1 << 20,
	"gib": 1 << 30,
	"tib": 1 << 40,
	"pib": 1 << 50,
}

// ParseQuota parses a size such as "500G", "500 GB", "1.5T", "200GiB" or
// "0". The input is case-insensitive and may have surrounding spaces and
// one space between the number and the unit. The number is decimal digits
// with an optional fraction ("1.5"); signs, exponents and other forms are
// rejected. Units:
//
//   - none or B: bytes;
//   - K, KB, M, MB, G, GB, T, TB, P, PB: powers of 1000 (500G = 500×10^9);
//   - KiB, MiB, GiB, TiB, PiB: powers of 1024.
//
// The result is rounded down to whole bytes and must be at most MaxQuota.
// The arithmetic is exact (no floating point).
func ParseQuota(s string) (uint64, error) {
	in := strings.TrimSpace(s)
	if in == "" {
		return 0, errors.New("empty size; use for example 500G, 1.5T or 200GiB")
	}
	// Split into the number and the unit.
	i := 0
	for i < len(in) && (in[i] >= '0' && in[i] <= '9' || in[i] == '.') {
		i++
	}
	num, unit := in[:i], strings.ToLower(in[i:])
	if strings.HasPrefix(unit, " ") {
		unit = unit[1:] // one space between number and unit
	}
	intPart, frac, hasDot := strings.Cut(num, ".")
	if intPart == "" || (hasDot && frac == "") || strings.Contains(frac, ".") {
		return 0, fmt.Errorf("invalid size %q: expected a number such as 500 or 1.5, then a unit", s)
	}
	mult, ok := quotaUnits[unit]
	if !ok {
		return 0, fmt.Errorf("invalid size %q: unknown unit (use B, K/KB, M/MB, G/GB, T/TB, P/PB or KiB to PiB)", s)
	}

	// value = (intPart || frac) * mult / 10^len(frac), rounded down.
	digits, ok := new(big.Int).SetString(intPart+frac, 10)
	if !ok {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	v := new(big.Int).Mul(digits, big.NewInt(mult))
	v.Quo(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(len(frac))), nil))
	if v.Cmp(big.NewInt(MaxQuota)) > 0 {
		return 0, fmt.Errorf("size %q is too large (at most %d bytes)", s, uint64(MaxQuota))
	}
	return v.Uint64(), nil
}

// FormatQuota prints n with the largest decimal unit that gives a value of
// at least 1, with at most one decimal place (rounded down, so a quota is
// never overstated) and no trailing ".0": "500 GB", "1.5 TB", "0 B".
func FormatQuota(n uint64) string {
	units := []struct {
		name string
		size uint64
	}{
		{"PB", 1e15}, {"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3},
	}
	for _, u := range units {
		if n >= u.size {
			whole := n / u.size
			tenth := (n % u.size) / (u.size / 10)
			if tenth == 0 {
				return fmt.Sprintf("%d %s", whole, u.name)
			}
			return fmt.Sprintf("%d.%d %s", whole, tenth, u.name)
		}
	}
	return fmt.Sprintf("%d B", n)
}

// QuotaField prints n for a form field whose text is read back with
// ParseQuota, so that a form saved unchanged keeps the value to the byte
// (FormatQuota rounds down and would lower it: 1 GiB shows as "1 GB").
// It picks the shortest exact text among a decimal unit with up to three
// decimals ("500 GB", "1.25 TB"), a whole binary unit ("1 GiB",
// "1536 MiB") and bytes ("1073741825 B"); a tie goes to the decimal
// form. 0 is "0".
func QuotaField(n uint64) string {
	if n == 0 {
		return "0"
	}
	best := fmt.Sprintf("%d B", n)
	try := func(s string) {
		if len(s) < len(best) {
			if v, err := ParseQuota(s); err == nil && v == n {
				best = s
			}
		}
	}
	decimal := []struct {
		name string
		size uint64
	}{{"PB", 1e15}, {"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3}}
	for _, u := range decimal {
		if n < u.size {
			continue
		}
		whole, rem := n/u.size, n%u.size
		if rem == 0 {
			try(fmt.Sprintf("%d %s", whole, u.name))
			continue
		}
		// rem/size as a decimal fraction of at most three digits.
		for d, scale := 1, u.size/10; d <= 3 && scale > 0; d, scale = d+1, scale/10 {
			if rem%scale == 0 {
				try(fmt.Sprintf("%d.%0*d %s", whole, d, rem/scale, u.name))
				break
			}
		}
	}
	for _, u := range []struct {
		name  string
		shift uint
	}{{"PiB", 50}, {"TiB", 40}, {"GiB", 30}, {"MiB", 20}, {"KiB", 10}} {
		if n>>u.shift > 0 && n%(1<<u.shift) == 0 {
			try(fmt.Sprintf("%d %s", n>>u.shift, u.name))
		}
	}
	return best
}
