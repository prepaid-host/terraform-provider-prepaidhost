// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package testapi

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// VM firewall like RootserverFirewallController on top of Proxmox:
//
//   - GET    /rootserver/{id}/firewall             {"success":true,"data":{"rules":[...],"options":{...}}} — only the
//     customer rules, each with its absolute Proxmox "pos" and the "digest"
//   - POST   /rootserver/{id}/firewall             {type, action, proto, dport, sport, source, dest, comment, enabled};
//     the rule is inserted directly below the leading system rules (on top of the customer rules)
//   - PUT    /rootserver/{id}/firewall/{pos}        same fields without enabled; enable is kept, empty fields are deleted,
//     fields the API does not know (macro, log, ...) stay
//   - PUT    /rootserver/{id}/firewall/{pos}/toggle {enabled}
//   - DELETE /rootserver/{id}/firewall/{pos}
//
// Errors use the controller's shape {"success":false,"message":"..."}:
// 404 for an unknown server or position, 403 for a system rule or a
// suspended server, 500 when Proxmox refused. Validation errors are the
// API's VALIDATION_ERROR envelope.
//
// The rules of a server live in "firewall" ([]map[string]any, Proxmox
// order); a server without that attribute starts with SystemFirewallRules.
func init() {
	register(func(s *Server) {
		s.Handle(http.MethodGet, "/rootserver/{id}/firewall", handleListFirewall)
		s.Handle(http.MethodPost, "/rootserver/{id}/firewall", handleCreateFirewallRule)
		s.Handle(http.MethodPut, "/rootserver/{id}/firewall/{pos}", handleUpdateFirewallRule)
		s.Handle(http.MethodPut, "/rootserver/{id}/firewall/{pos}/toggle", handleToggleFirewallRule)
		s.Handle(http.MethodDelete, "/rootserver/{id}/firewall/{pos}", handleDeleteFirewallRule)
	})
}

// SystemFirewallRules are the infrastructure rules a new server starts with:
// anti-spoofing and the outbound mail block. They reference IPSets ("+..."),
// so the API hides them and refuses to change them.
func SystemFirewallRules() []map[string]any {
	return []map[string]any{
		{"type": "in", "action": "DROP", "source": "+ipfilter-net0", "enable": 1, "comment": "anti-spoofing"},
		{"type": "out", "action": "DROP", "proto": "tcp", "dport": "25", "source": "+guest/ipfilter-net0", "enable": 1, "comment": "mail block"},
	}
}

var (
	portListPattern = regexp.MustCompile(`^(\d{1,5})([-:]\d{1,5})?(,(\d{1,5})([-:]\d{1,5})?)*$`)
	portRange       = regexp.MustCompile(`^(\d+)\s*-\s*(\d+)$`)
)

// firewallRuleFields are the rule fields the API takes.
var firewallRuleFields = []string{"proto", "dport", "sport", "source", "dest", "comment"}

func firewallRules(attrs map[string]any) []map[string]any {
	rules, ok := attrs["firewall"].([]map[string]any)
	if !ok {
		rules = SystemFirewallRules()
		attrs["firewall"] = rules
	}
	return rules
}

func manageable(rule map[string]any) bool {
	t, _ := rule["type"].(string)
	if t != "in" && t != "out" {
		return false
	}
	for _, f := range []string{"source", "dest"} {
		if v, _ := rule[f].(string); strings.HasPrefix(v, "+") {
			return false
		}
	}
	return true
}

func firewallDigest(attrs map[string]any) string {
	n, _ := attrs["firewall_version"].(int)
	return "digest-" + strconv.Itoa(n)
}

func bumpFirewall(attrs map[string]any, rules []map[string]any) {
	attrs["firewall"] = rules
	n, _ := attrs["firewall_version"].(int)
	attrs["firewall_version"] = n + 1
}

func firewallFail(status int, message string) Response {
	return Raw(status, map[string]any{"success": false, "message": message})
}

func firewallOK(message string) Response {
	return Raw(http.StatusOK, map[string]any{"success": true, "message": message})
}

func firewallServer(st *State, r *Request) (map[string]any, *Response) {
	attrs, ok := st.anyServer(r)
	if !ok {
		resp := firewallFail(http.StatusNotFound, "Server not found.")
		return nil, &resp
	}
	if suspended, _ := attrs["suspended"].(bool); suspended {
		resp := firewallFail(http.StatusForbidden, "The server is suspended.")
		return nil, &resp
	}
	return attrs, nil
}

func handleListFirewall(st *State, r *Request) Response {
	attrs, fail := firewallServer(st, r)
	if fail != nil {
		return *fail
	}
	out := []any{}
	for pos, rule := range firewallRules(attrs) {
		if !manageable(rule) {
			continue
		}
		cp := copyMap(rule)
		cp["pos"] = pos
		cp["digest"] = firewallDigest(attrs)
		cp["ipversion"] = 4
		out = append(out, cp)
	}
	options, ok := attrs["firewall_options"].(map[string]any)
	if !ok {
		options = map[string]any{"enable": 1, "policy_in": "DROP", "policy_out": "ACCEPT"}
	}
	return Raw(http.StatusOK, map[string]any{"success": true, "data": map[string]any{"rules": out, "options": options}})
}

// validateFirewallRule applies the API's request rules; it returns the
// error response or nil.
func validateFirewallRule(body map[string]any) *Response {
	bad := func(field, msg string) *Response {
		resp := Fail(http.StatusUnprocessableEntity, "VALIDATION_ERROR", msg, map[string]any{"details": map[string]any{field: []any{msg}}})
		return &resp
	}
	if t, _ := body["type"].(string); t != "in" && t != "out" {
		return bad("type", "The selected type is invalid.")
	}
	switch a, _ := body["action"].(string); a {
	case "ACCEPT", "DROP", "REJECT":
	default:
		return bad("action", "The selected action is invalid.")
	}
	if p, _ := body["proto"].(string); p != "" && p != "tcp" && p != "udp" && p != "icmp" {
		return bad("proto", "The selected proto is invalid.")
	}
	for _, f := range []string{"dport", "sport"} {
		v, _ := body[f].(string)
		if v == "" {
			continue
		}
		if !portListPattern.MatchString(v) {
			return bad(f, "The "+f+" format is invalid.")
		}
		for _, tok := range strings.Split(strings.ReplaceAll(v, "-", ":"), ",") {
			lo, hi, isRange := strings.Cut(tok, ":")
			l, _ := strconv.Atoi(lo)
			h := l
			if isRange {
				h, _ = strconv.Atoi(hi)
			}
			if min(l, h) <= 25 && 25 <= max(l, h) {
				return bad(f, "Port 25 is managed by the platform.")
			}
		}
	}
	return nil
}

// ruleFromBody builds the Proxmox fields like the controller: ranges "a-b"
// become "a:b", blanks in address lists are removed.
func ruleFromBody(body map[string]any, rule map[string]any, clearMissing bool) {
	rule["type"] = body["type"]
	rule["action"] = body["action"]
	for _, f := range firewallRuleFields {
		v, _ := body[f].(string)
		if v == "" {
			if clearMissing {
				delete(rule, f)
			}
			continue
		}
		switch f {
		case "dport", "sport":
			toks := strings.Split(v, ",")
			for i, t := range toks {
				toks[i] = portRange.ReplaceAllString(strings.TrimSpace(t), "$1:$2")
			}
			v = strings.Join(toks, ",")
		case "source", "dest":
			v = strings.Join(strings.Fields(v), "")
		}
		rule[f] = v
	}
}

func handleCreateFirewallRule(st *State, r *Request) Response {
	attrs, fail := firewallServer(st, r)
	if fail != nil {
		return *fail
	}
	body := r.BodyMap()
	if resp := validateFirewallRule(body); resp != nil {
		return *resp
	}
	rule := map[string]any{"enable": 1}
	if e, ok := body["enabled"].(bool); ok && !e {
		rule["enable"] = 0
	}
	ruleFromBody(body, rule, false)

	rules := firewallRules(attrs)
	pos := 0
	for pos < len(rules) && !manageable(rules[pos]) {
		pos++
	}
	next := append(append(append([]map[string]any{}, rules[:pos]...), rule), rules[pos:]...)
	bumpFirewall(attrs, next)
	return firewallOK("Rule added.")
}

// customerRule resolves {pos} like customerRuleOrFail.
func customerRule(attrs map[string]any, r *Request) (int, *Response) {
	pos, err := strconv.Atoi(r.Param("pos"))
	rules := firewallRules(attrs)
	if err != nil || pos < 0 || pos >= len(rules) {
		resp := firewallFail(http.StatusNotFound, "Firewall rule not found.")
		return 0, &resp
	}
	if !manageable(rules[pos]) {
		resp := firewallFail(http.StatusForbidden, "System rules cannot be changed.")
		return 0, &resp
	}
	return pos, nil
}

func handleUpdateFirewallRule(st *State, r *Request) Response {
	attrs, fail := firewallServer(st, r)
	if fail != nil {
		return *fail
	}
	body := r.BodyMap()
	if resp := validateFirewallRule(body); resp != nil {
		return *resp
	}
	pos, fail := customerRule(attrs, r)
	if fail != nil {
		return *fail
	}
	rules := append([]map[string]any(nil), firewallRules(attrs)...)
	rule := copyMap(rules[pos])
	ruleFromBody(body, rule, true)
	rules[pos] = rule
	bumpFirewall(attrs, rules)
	return firewallOK("Rule updated.")
}

func handleToggleFirewallRule(st *State, r *Request) Response {
	attrs, fail := firewallServer(st, r)
	if fail != nil {
		return *fail
	}
	enabled, ok := r.BodyMap()["enabled"].(bool)
	if !ok {
		return Fail(http.StatusUnprocessableEntity, "VALIDATION_ERROR", "The enabled field is required.", nil)
	}
	pos, fail := customerRule(attrs, r)
	if fail != nil {
		return *fail
	}
	rules := append([]map[string]any(nil), firewallRules(attrs)...)
	rule := copyMap(rules[pos])
	rule["enable"] = map[bool]int{true: 1, false: 0}[enabled]
	rules[pos] = rule
	bumpFirewall(attrs, rules)
	return firewallOK("Rule toggled.")
}

func handleDeleteFirewallRule(st *State, r *Request) Response {
	attrs, fail := firewallServer(st, r)
	if fail != nil {
		return *fail
	}
	pos, fail := customerRule(attrs, r)
	if fail != nil {
		return *fail
	}
	rules := firewallRules(attrs)
	next := append(append([]map[string]any{}, rules[:pos]...), rules[pos+1:]...)
	bumpFirewall(attrs, next)
	return firewallOK("Rule deleted.")
}

// SetFirewall replaces all rules of a server (system rules included) — to
// seed rules or change them outside Terraform.
func (s *Server) SetFirewall(serverID int64, rules []map[string]any) {
	s.With(func(st *State) {
		attrs, ok := st.Resource(ResourceCloudServer, serverID)
		if !ok {
			attrs, ok = st.Resource(ResourceRootserver, serverID)
		}
		if ok {
			cp := make([]map[string]any, len(rules))
			for i, r := range rules {
				cp[i] = copyMap(r)
			}
			bumpFirewall(attrs, cp)
		}
	})
}

// Firewall returns all rules of a server in Proxmox order (system rules included).
func (s *Server) Firewall(serverID int64) []map[string]any {
	var out []map[string]any
	s.With(func(st *State) {
		attrs, ok := st.Resource(ResourceCloudServer, serverID)
		if !ok {
			attrs, ok = st.Resource(ResourceRootserver, serverID)
		}
		if ok {
			for _, r := range firewallRules(attrs) {
				out = append(out, copyMap(r))
			}
		}
	})
	return out
}
