//go:build linux

package main

import "testing"

func TestIsProcStatGone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stat string
		want bool
	}{
		{name: "zombie", stat: "13588 (peasant) Z 1 13588 13588 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 123 0 0\n", want: true},
		{name: "dead", stat: "13588 (peasant) X 1 13588 13588 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 123 0 0\n", want: true},
		{name: "comm_with_parens_zombie", stat: "13588 (peasant (web)) Z 1 13588 13588 0 -1\n", want: true},
		{name: "sleeping", stat: "13588 (peasant) S 1 13588 13588 0 -1\n", want: false},
		{name: "running", stat: "13588 (peasant) R 1 13588 13588 0 -1\n", want: false},
		{name: "malformed", stat: "13588 peasant", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isProcStatGone([]byte(tc.stat)); got != tc.want {
				t.Fatalf("isProcStatGone(%q) = %v, want %v", tc.stat, got, tc.want)
			}
		})
	}
}
