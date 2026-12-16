package user

import (
	"slices"
	"strings"
	"testing"
)

func TestScopedPossibleRouteDefaults(t *testing.T) {
	const at int64 = 10000000
	for _, c := range []struct {
		expr string
		want []string
	}{
		{"", []string{}},
		{"initial.example,last.example", []string{"last.example"}},
		{"a.example(Uios),b.example", []string{"a.example", "b.example"}},
		{"a.example(Uios),b.example(U!ios),c.example", []string{"a.example", "b.example"}},
		{"a.example(Unone),b.example(U!ios),c.example(Uios),d.example", []string{"a.example", "b.example", "c.example"}},
		{"a.example(Uios),b.example(Uios-app),c.example", []string{"a.example", "c.example"}},
		{"a.example(Uios|!pro),b.example(Uios|!pro),c.example(Upro),d.example", []string{"a.example", "c.example", "d.example"}},
		{"a.example(Uios|!pro),b.example(Upro),c.example(Uios),d.example", []string{"a.example", "b.example", "d.example"}},
		{"a.example(Uios|!pro),b.example(Upro|!ios),c.example(Uios|!pro),d.example", []string{"a.example", "b.example", "d.example"}},
		{"a.example(U!ios),b.example(U!pro),c.example", []string{"a.example", "b.example", "c.example"}},
		{"a.example(UNONE),b.example(U!ios),c.example(UNONE),d.example(U!ios),e.example", []string{"a.example", "b.example", "e.example"}},
		{"a.example(Ufoo|Ubar|Ubaz|Utest|Uabcd|Ulast),b.example(Ufoobar),c.example", []string{"a.example", "c.example"}},
		{"a.example(Uios1-19),b.example(Uios20-30),c.example(1-20),d.example(U!ios),e.example", []string{"b.example", "c.example"}},
		{"fallback.example,a.example(P2-4),b.example(Uios),c.example(P5-5),d.example(U!ios)", []string{"b.example", "c.example"}},
		{"a.example(D>3),b.example(Uios),c.example(D1-3),d.example", []string{"b.example", "c.example"}},
		{"a.example(D<=2),b.example(D3),c.example(Uios)", []string{"b.example"}},
		{"a.example(21-29),b.example(P7-8)", []string{}},
		{"A.example.(Uios),a.example(U!ios),b.example", []string{"a.example"}},
		{"a.example(Uios|!ios),b.example(Uios21-23)", []string{}},
		{"a.example(U!),b.example(Uios),c.example", []string{"a.example", "b.example", "c.example"}},
	} {
		if got := PossibleRouteDefaultHostsAt(c.expr, 20, 5, at-3*86400, at); !slices.Equal(got, c.want) {
			t.Errorf("%s gave %v, want %v", c.expr, got, c.want)
		}
	}
	if got := PossibleRouteDefaultHosts("a.example(Uios),b.example", 20, 5, 0); len(got) != 2 {
		t.Fatalf("no current-time defaults: %v", got)
	}
}

func TestScopedPossibleRouteDefaultsMatchConcreteClients(t *testing.T) {
	rules := []string{"Ua", "Ub", "Uab", "U!a", "U!b", "Ublank", "Uab|U!b", "Ua|U!ab", "U!a|U!b", "Ublank|Ub|U!ab", "Ua|Ub"}
	// All satisfiable truth assignments of substring tests "a", "b" and "ab",
	// plus an absent UA. Enumerate clients only in the reference implementation.
	clients := []string{"", ".", "a", "b", "ab", "a.b"}
	for _, first := range rules {
		for _, second := range rules {
			for _, third := range rules {
				expr := "a.example(" + first + "),b.example(" + second + "),c.example(" + third + "),d.example"
				want := map[string]bool{}
				for _, ua := range clients {
					if h, ok := parseServerHostByCondition(expr, serverFetchUser{ID: 1}, ua, 10); ok {
						want[h] = true
					}
				}
				got := PossibleRouteDefaultHostsAt(expr, 1, 0, 0, 10)
				if len(got) != len(want) {
					t.Fatalf("%s got %v, want %v", expr, got, want)
				}
				for _, host := range got {
					if !want[strings.ToLower(host)] {
						t.Fatalf("%s unreachable %s", expr, host)
					}
				}
			}
		}
	}
}
