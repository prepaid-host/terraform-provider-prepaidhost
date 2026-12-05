// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"math/rand"
	"testing"
)

// simFirewall applies a step with the API's semantics: create on top, PUT
// keeps enable and unsupported settings, toggle only flips enable.
func simFirewall(cur []fwRule, desired []fwRule, s fwStep) []fwRule {
	next := append([]fwRule(nil), cur...)
	switch s.Kind {
	case fwCreate:
		r := desired[s.Desired]
		r.Unsupported = nil
		next = append([]fwRule{r}, next...)
	case fwUpdate:
		r := desired[s.Desired]
		r.Enabled = cur[s.Current].Enabled
		r.Unsupported = cur[s.Current].Unsupported
		next[s.Current] = r
	case fwToggle:
		next[s.Current].Enabled = desired[s.Desired].Enabled
	case fwDelete:
		next = append(next[:s.Current], next[s.Current+1:]...)
	}
	return next
}

// converge runs the planner against the simulation and returns the number of writes.
func converge(t *testing.T, cur, desired []fwRule) int {
	t.Helper()
	limit := 4*(len(cur)+len(desired)) + 10
	for n := 0; ; n++ {
		s, done := nextFirewallStep(cur, desired)
		if done {
			if len(cur) != len(desired) {
				t.Fatalf("done with %d rules, want %d", len(cur), len(desired))
			}
			for i := range cur {
				if !ruleEqual(cur[i], desired[i]) {
					t.Fatalf("done, but rule %d = %s, want %s", i, cur[i].describe(), desired[i].describe())
				}
			}
			return n
		}
		if n >= limit {
			t.Fatalf("no convergence after %d writes", n)
		}
		cur = simFirewall(cur, desired, s)
	}
}

func port(p string) fwRule {
	return fwRule{Type: "in", Action: "ACCEPT", Proto: "tcp", Dport: p, Enabled: true}
}

func TestFirewallPlan_Costs(t *testing.T) {
	a, b, c, d := port("22"), port("80"), port("443"), port("8080")
	off := b
	off.Enabled = false
	macro := fwRule{Type: "in", Action: "ACCEPT", Enabled: true, Unsupported: []string{"macro=SSH"}}

	for name, tc := range map[string]struct {
		cur, want []fwRule
		writes    int
	}{
		"equal":                 {[]fwRule{a, b, c}, []fwRule{a, b, c}, 0},
		"empty to three":        {nil, []fwRule{a, b, c}, 3},
		"three to empty":        {[]fwRule{a, b, c}, nil, 3},
		"prepend one":           {[]fwRule{b, c}, []fwRule{a, b, c}, 1},
		"remove middle":         {[]fwRule{a, b, c}, []fwRule{a, c}, 1},
		"remove last":           {[]fwRule{a, b, c}, []fwRule{a, b}, 1},
		"change one":            {[]fwRule{a, b, c}, []fwRule{a, d, c}, 1},
		"disable one":           {[]fwRule{a, b, c}, []fwRule{a, off, c}, 1},
		"swap two":              {[]fwRule{a, b}, []fwRule{b, a}, 2},
		"append one":            {[]fwRule{a, b}, []fwRule{a, b, c}, 3},
		"unsupported replaced":  {[]fwRule{macro}, []fwRule{a}, 2},
		"duplicates":            {nil, []fwRule{a, a}, 2},
		"port range normalized": {[]fwRule{port("1000:2000")}, []fwRule{port("1000-2000")}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := converge(t, tc.cur, tc.want); got != tc.writes {
				t.Errorf("writes = %d, want %d", got, tc.writes)
			}
		})
	}
}

// Any start and any target converge, with at most a bounded number of writes.
func TestFirewallPlan_RandomConverges(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	pool := []fwRule{port("22"), port("80"), port("443"), port("25000"), {Type: "out", Action: "DROP", Dest: "198.51.100.0/24", Enabled: true}}
	random := func(n int, allowUnsupported bool) []fwRule {
		out := make([]fwRule, n)
		for i := range out {
			r := pool[rng.Intn(len(pool))]
			r.Enabled = rng.Intn(4) != 0
			if allowUnsupported && rng.Intn(6) == 0 {
				r.Unsupported = []string{"log=info"}
			}
			out[i] = r
		}
		return out
	}
	for i := 0; i < 2000; i++ {
		cur, want := random(rng.Intn(8), true), random(rng.Intn(8), false)
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if got, bound := converge(t, cur, want), 2*len(cur)+2*len(want); got > bound {
				t.Errorf("writes = %d, more than %d", got, bound)
			}
		})
	}
}

func TestRuleFromAPI(t *testing.T) {
	r, err := ruleFromAPI(map[string]any{
		"pos": float64(3), "type": "in", "action": "ACCEPT", "proto": "tcp", "dport": "22",
		"enable": float64(0), "digest": "x", "ipversion": float64(4), "log": "nolog",
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Pos != 3 || r.Enabled || len(r.Unsupported) != 0 || r.Dport != "22" {
		t.Errorf("got %+v", r)
	}
	r, _ = ruleFromAPI(map[string]any{"pos": float64(0), "type": "in", "action": "ACCEPT", "macro": "SSH", "enable": float64(1)})
	if len(r.Unsupported) != 1 || r.Unsupported[0] != "macro=SSH" || !r.Enabled {
		t.Errorf("got %+v", r)
	}
	if _, err := ruleFromAPI(map[string]any{"type": "in"}); err == nil {
		t.Error("a rule without pos must be an error")
	}
}
