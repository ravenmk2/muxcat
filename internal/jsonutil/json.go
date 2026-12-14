// Package jsonutil decodes connector data without rounding untyped JSON numbers.
package jsonutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// Unmarshal keeps numbers in interface fields as json.Number and accepts
// exactly one JSON value, including when the destination is a typed struct.
func Unmarshal(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if len(bytes.Trim(raw[dec.InputOffset():], " \t\r\n")) != 0 {
		return errors.New("unexpected data after JSON value")
	}
	return nil
}

// Int64 reads an integer field from a response decoded with Unmarshal.
func Int64(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	return Integer(n)
}

// Integer converts an exact JSON integer (including decimal and exponent
// notation) to int64. Check the decimal scale before padding so that large
// exponents cannot cause oversized allocations.
func Integer(v json.Number) (int64, bool) {
	if n, err := v.Int64(); err == nil {
		return n, true
	}
	literal := v.String()
	if !strings.ContainsAny(literal, ".eE") {
		return 0, false
	}
	mantissa, exponent := literal, ""
	if i := strings.IndexAny(literal, "eE"); i >= 0 {
		mantissa, exponent = literal[:i], literal[i+1:]
	}
	unsigned, negative := strings.CutPrefix(mantissa, "-")
	whole, frac, _ := strings.Cut(unsigned, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return 0, true
	}
	exp := 0
	if exponent != "" {
		var err error
		exp, err = strconv.Atoi(exponent)
		if err != nil || exp < -len(digits) || exp > len(frac)+19 {
			return 0, false
		}
	}
	significant := strings.TrimRight(digits, "0")
	zeros := exp - len(frac) + (len(digits) - len(significant))
	if zeros < 0 || zeros > 19-len(significant) {
		return 0, false
	}
	decimal := significant + strings.Repeat("0", zeros)
	if negative {
		decimal = "-" + decimal
	}
	n, err := strconv.ParseInt(decimal, 10, 64)
	return n, err == nil
}
