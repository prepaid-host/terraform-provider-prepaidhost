// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"sort"
	"strings"
)

// The firewall API addresses rules only by their position, inserts new rules
// only on top of the customer rules (directly below the system rules), keeps
// a rule's enable flag on PUT (toggle changes it) and cannot clear fields it
// does not know (macro, log, ...). There is no "replace all" call.
//
// prepaidhost_firewall therefore converges step by step: before every single
// write it reads the rules again and computes the next step from that fresh
// list (nextFirewallStep). A position is only ever used right after it was
// read, so positions shifting between writes — by an earlier step or by a
// change made elsewhere — cannot make it touch the wrong rule.

// fwRule is one customer rule, from the API or from the configuration.
type fwRule struct {
	Type    string
	Action  string
	Proto   string
	Dport   string
	Sport   string
	Source  string
	Dest    string
	Comment string
	Enabled bool

	// Unsupported lists settings of an API rule the provider cannot express
	// (e.g. "macro=SSH"); such a rule can only be deleted and recreated.
	Unsupported []string
	// Pos is the absolute position of an API rule (Proxmox counts the hidden
	// system rules too).
	Pos int64
}

// normPorts writes a port list the way Proxmox stores it: "a-b" ranges as
// "a:b", no blanks.
func normPorts(s string) string {
	if s == "" {
		return ""
	}
	toks := strings.Split(s, ",")
	for i, t := range toks {
		t = strings.TrimSpace(t)
		if lo, hi, ok := strings.Cut(t, "-"); ok {
			t = strings.TrimSpace(lo) + ":" + strings.TrimSpace(hi)
		}
		toks[i] = t
	}
	return strings.Join(toks, ",")
}

// normAddrs removes the blanks the API strips from address lists.
func normAddrs(s string) string { return strings.Join(strings.Fields(s), "") }

// sameFields compares everything but the enable flag, as the API stores it.
func sameFields(a, b fwRule) bool {
	return a.Type == b.Type && a.Action == b.Action && a.Proto == b.Proto &&
		normPorts(a.Dport) == normPorts(b.Dport) && normPorts(a.Sport) == normPorts(b.Sport) &&
		normAddrs(a.Source) == normAddrs(b.Source) && normAddrs(a.Dest) == normAddrs(b.Dest) &&
		a.Comment == b.Comment
}

// ruleEqual reports whether an API rule already is the configured rule.
func ruleEqual(api, want fwRule) bool {
	return len(api.Unsupported) == 0 && api.Enabled == want.Enabled && sameFields(api, want)
}

// fixCost is the number of writes that turn API rule a into want in place:
// a PUT for the fields, a toggle for the enable flag.
func fixCost(a, want fwRule) int {
	c := 0
	if !sameFields(a, want) {
		c++
	}
	if a.Enabled != want.Enabled {
		c++
	}
	return c
}

type fwStepKind int

const (
	fwCreate fwStepKind = iota // POST desired[Desired] (lands on top of the customer rules)
	fwUpdate                   // PUT current[Current] := desired[Desired] (fields)
	fwToggle                   // PUT current[Current]/toggle := desired[Desired].Enabled
	fwDelete                   // DELETE current[Current]
)

func (k fwStepKind) String() string {
	return [...]string{"create", "update", "toggle", "delete"}[k]
}

// fwStep is one write. Current indexes the freshly read list, Desired the configuration.
type fwStep struct {
	Kind    fwStepKind
	Current int
	Desired int
}

// nextFirewallStep returns the next write that brings current closer to
// desired, or done=true when they are equal. The order of the phases:
//
//  1. delete rules with settings the provider cannot express (bottom first);
//  2. too few rules: create the missing ones on top, last missing first, so
//     that desired[0..k) end up on top in order;
//  3. too many rules: delete the ones whose removal leaves the cheapest
//     in-place fix (bottom first);
//  4. same number: fix the first differing position in place (PUT, then toggle).
//
// Every phase strictly shrinks a finite measure (unsupported rules, length
// difference, differing positions), so repeated calls on the resulting lists
// end with done=true — unless the API stores a value differently than sent,
// which the caller detects as a repeated step.
func nextFirewallStep(current, desired []fwRule) (fwStep, bool) {
	for i := len(current) - 1; i >= 0; i-- {
		if len(current[i].Unsupported) > 0 {
			return fwStep{Kind: fwDelete, Current: i}, false
		}
	}
	switch {
	case len(current) < len(desired):
		return fwStep{Kind: fwCreate, Desired: len(desired) - len(current) - 1}, false
	case len(current) > len(desired):
		keep := cheapestKeep(current, desired)
		for i := len(current) - 1; i >= 0; i-- {
			if !keep[i] {
				return fwStep{Kind: fwDelete, Current: i}, false
			}
		}
	}
	for i := range current {
		if ruleEqual(current[i], desired[i]) {
			continue
		}
		if !sameFields(current[i], desired[i]) {
			return fwStep{Kind: fwUpdate, Current: i, Desired: i}, false
		}
		return fwStep{Kind: fwToggle, Current: i, Desired: i}, false
	}
	return fwStep{}, true
}

// cheapestKeep picks len(desired) of the current rules (in order) to keep so
// that fixing them in place costs the fewest writes; ties keep rules further
// up. It returns which current rules to keep.
func cheapestKeep(current, desired []fwRule) []bool {
	n, m := len(current), len(desired)
	const inf = 1 << 30
	// cost[i][j]: cheapest fix of desired[j:] from current[i:], keeping exactly m-j of them.
	cost := make([][]int, n+1)
	for i := range cost {
		cost[i] = make([]int, m+1)
		for j := range cost[i] {
			cost[i][j] = inf
		}
	}
	cost[n][m] = 0
	for i := n - 1; i >= 0; i-- {
		for j := m; j >= 0; j-- {
			best := inf
			if j < m && cost[i+1][j+1] < inf {
				best = fixCost(current[i], desired[j]) + cost[i+1][j+1]
			}
			if n-i > m-j && cost[i+1][j] < best { // drop current[i]
				best = cost[i+1][j]
			}
			cost[i][j] = best
		}
	}
	keep := make([]bool, n)
	for i, j := 0, 0; i < n; i++ {
		if j < m && cost[i+1][j+1] < inf && fixCost(current[i], desired[j])+cost[i+1][j+1] == cost[i][j] {
			keep[i] = true
			j++
		}
	}
	return keep
}

// unsupportedSettings lists the settings of a raw API rule the provider cannot manage.
func unsupportedSettings(raw map[string]any) []string {
	var out []string
	for _, k := range []string{"macro", "iface", "icmp-type", "log"} {
		v := strings.TrimSpace(anyString(raw[k]))
		if v == "" || (k == "log" && v == "nolog") {
			continue
		}
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func anyString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprint(x)
	default:
		return fmt.Sprint(x)
	}
}

// ruleFromAPI converts a raw rule of GET /rootserver/{id}/firewall.
func ruleFromAPI(raw map[string]any) (fwRule, error) {
	pos, ok := raw["pos"].(float64)
	if !ok {
		return fwRule{}, fmt.Errorf("the API listed a firewall rule without position: %v", raw)
	}
	enabled := true // Proxmox lists enable for every rule; a missing flag counts as on, like the API's create default
	if e, ok := raw["enable"]; ok && e != nil {
		enabled = anyString(e) != "0" && anyString(e) != "false"
	}
	return fwRule{
		Type:        anyString(raw["type"]),
		Action:      anyString(raw["action"]),
		Proto:       anyString(raw["proto"]),
		Dport:       anyString(raw["dport"]),
		Sport:       anyString(raw["sport"]),
		Source:      anyString(raw["source"]),
		Dest:        anyString(raw["dest"]),
		Comment:     anyString(raw["comment"]),
		Enabled:     enabled,
		Unsupported: unsupportedSettings(raw),
		Pos:         int64(pos),
	}, nil
}

// requestBody is the body of POST (withEnabled) and PUT for a rule: empty
// fields are left out, which makes PUT delete them.
func (r fwRule) requestBody(withEnabled bool) map[string]any {
	b := map[string]any{"type": r.Type, "action": r.Action}
	for k, v := range map[string]string{
		"proto": r.Proto, "dport": r.Dport, "sport": r.Sport,
		"source": r.Source, "dest": r.Dest, "comment": r.Comment,
	} {
		if v != "" {
			b[k] = v
		}
	}
	if withEnabled {
		b["enabled"] = r.Enabled
	}
	return b
}

// describe renders a rule for error messages.
func (r fwRule) describe() string {
	parts := []string{r.Type, r.Action}
	for _, kv := range [][2]string{{"proto", r.Proto}, {"dport", r.Dport}, {"sport", r.Sport}, {"source", r.Source}, {"dest", r.Dest}, {"comment", r.Comment}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+"="+kv[1])
		}
	}
	if !r.Enabled {
		parts = append(parts, "disabled")
	}
	parts = append(parts, r.Unsupported...)
	return strings.Join(parts, " ")
}
