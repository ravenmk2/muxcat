package jsonutil

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExactIntegers(t *testing.T) {
	for _, tc := range []struct {
		s  string
		n  int64
		ok bool
	}{
		{"9.007199254740993e15", 9007199254740993, true},
		{"-9.223372036854775808e18", -9223372036854775808, true},
		{"9223372036854775807.000", 9223372036854775807, true},
		{"9007199254740993." + strings.Repeat("0", 100), 9007199254740993, true},
		{"0.00001e5", 1, true}, {"1e9999999999999999999999", 0, false},
		{"9223372036854775808", 0, false}, {"1.0001", 0, false}, {"1e-99", 0, false},
	} {
		n, ok := Integer(json.Number(tc.s))
		if ok != tc.ok || ok && n != tc.n {
			t.Errorf("Integer(%s) = %d, %v", tc.s, n, ok)
		}
	}
}
