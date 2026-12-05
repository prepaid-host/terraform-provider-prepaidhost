// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package testapi

import (
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// DefaultPTR is what an IPv4 address without an own PTR record resolves to.
const DefaultPTR = "ip.rdns.prepaid-host.com"

// Reverse DNS like RootserverRdnsController:
//
//   - GET    /rootserver/{id}/rdns  [{address, family, hostname[, record_id]}]: every IPv4 (default PTR when unset),
//     plus the IPv6 PTR records of the server's /64.
//   - PUT    /rootserver/{id}/rdns  {address, hostname} → {address, hostname}; 422 ADDRESS_NOT_ON_SERVER
//   - DELETE /rootserver/{id}/rdns  {address}: IPv4 back to the default, IPv6 removed
//
// The server is a cloud server or a root server (same id space). Its IPv6
// prefix is the attribute "ipv6_prefix" (e.g. "2001:db8:1:2::"); PTRs are
// kept in "rdns" (map address → hostname).
//
// State.RdnsIPv6WithoutAddress mirrors the API at the time of writing: the
// IPv6 entries carry "address": null (the controller reads $record['address'],
// the service returns the key 'ipv6').
func init() {
	register(func(s *Server) {
		s.Handle(http.MethodGet, "/rootserver/{id}/rdns", handleListRdns)
		s.Handle(http.MethodPut, "/rootserver/{id}/rdns", handleSetRdns)
		s.Handle(http.MethodDelete, "/rootserver/{id}/rdns", handleDeleteRdns)
	})
}

// anyServer resolves {id} of a rootserver/{id}/… route to a cloud server or a root server.
func (st *State) anyServer(r *Request) (map[string]any, bool) {
	id, ok := r.ParamInt64("id")
	if !ok {
		return nil, false
	}
	if attrs, ok := st.Resource(ResourceCloudServer, id); ok {
		return attrs, true
	}
	return st.Resource(ResourceRootserver, id)
}

// serverIPv4 lists the IPv4 addresses of a cloud or root server.
func serverIPv4(attrs map[string]any) []string {
	if _, cloud := attrs["server_type"]; cloud {
		return []string{"203.0.113." + strconv.FormatInt(attrs["id"].(int64)%250, 10)}
	}
	var out []string
	if list, ok := attrs["ip_addresses"].([]map[string]any); ok {
		for _, a := range list {
			if s, _ := a["address"].(string); s != "" && !strings.Contains(s, ":") {
				out = append(out, s)
			}
		}
	}
	return out
}

func rdnsMap(attrs map[string]any) map[string]string {
	m, ok := attrs["rdns"].(map[string]string)
	if !ok {
		m = map[string]string{}
		attrs["rdns"] = m
	}
	return m
}

func serverOwnsAddress(attrs map[string]any, addr netip.Addr) bool {
	if addr.Is4() {
		for _, ip := range serverIPv4(attrs) {
			if ip == addr.String() {
				return true
			}
		}
		return false
	}
	prefix, _ := attrs["ipv6_prefix"].(string)
	base, err := netip.ParseAddr(strings.TrimSuffix(prefix, "/64"))
	if err != nil {
		return false
	}
	p, _ := base.Prefix(64)
	return p.Contains(addr)
}

func handleListRdns(st *State, r *Request) Response {
	attrs, ok := st.anyServer(r)
	if !ok {
		return abort404()
	}
	ptr := rdnsMap(attrs)
	out := []any{}
	for _, ip := range serverIPv4(attrs) {
		host := ptr[ip]
		if host == "" {
			host = DefaultPTR
		}
		out = append(out, map[string]any{"address": ip, "family": "ipv4", "hostname": host})
	}
	var v6 []string
	for addr := range ptr {
		if strings.Contains(addr, ":") {
			v6 = append(v6, addr)
		}
	}
	sort.Strings(v6)
	for i, addr := range v6 {
		var shown any = addr
		if st.RdnsIPv6WithoutAddress {
			shown = nil
		}
		out = append(out, map[string]any{"address": shown, "family": "ipv6", "hostname": ptr[addr], "record_id": 9000 + i})
	}
	return OK(out)
}

func rdnsAddress(st *State, r *Request) (map[string]any, netip.Addr, map[string]any, *Response) {
	attrs, ok := st.anyServer(r)
	if !ok {
		resp := abort404()
		return nil, netip.Addr{}, nil, &resp
	}
	body := r.BodyMap()
	raw, _ := body["address"].(string)
	addr, err := netip.ParseAddr(raw)
	if err != nil || !serverOwnsAddress(attrs, addr) {
		resp := Fail(http.StatusUnprocessableEntity, "ADDRESS_NOT_ON_SERVER", "The address "+raw+" does not belong to this server.", nil)
		return nil, netip.Addr{}, nil, &resp
	}
	return attrs, addr, body, nil
}

func handleSetRdns(st *State, r *Request) Response {
	attrs, addr, body, fail := rdnsAddress(st, r)
	if fail != nil {
		return *fail
	}
	host, _ := body["hostname"].(string)
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return Fail(http.StatusUnprocessableEntity, "VALIDATION_ERROR", "The hostname field is required.", nil)
	}
	rdnsMap(attrs)[addr.String()] = host
	return OK(map[string]any{"address": body["address"], "hostname": host})
}

func handleDeleteRdns(st *State, r *Request) Response {
	attrs, addr, body, fail := rdnsAddress(st, r)
	if fail != nil {
		return *fail
	}
	delete(rdnsMap(attrs), addr.String())
	var host any
	if addr.Is4() {
		host = DefaultPTR
	}
	return OK(map[string]any{"address": body["address"], "hostname": host})
}

// SetRdns sets a PTR record directly (as if changed outside Terraform); an
// empty hostname removes it.
func (s *Server) SetRdns(serverID int64, address, hostname string) {
	s.With(func(st *State) {
		attrs, ok := st.Resource(ResourceCloudServer, serverID)
		if !ok {
			attrs, ok = st.Resource(ResourceRootserver, serverID)
		}
		if !ok {
			return
		}
		if hostname == "" {
			delete(rdnsMap(attrs), address)
			return
		}
		rdnsMap(attrs)[address] = hostname
	})
}

// Rdns returns the PTR records stored for a server (address → hostname).
func (s *Server) Rdns(serverID int64) map[string]string {
	out := map[string]string{}
	s.With(func(st *State) {
		attrs, ok := st.Resource(ResourceCloudServer, serverID)
		if !ok {
			attrs, ok = st.Resource(ResourceRootserver, serverID)
		}
		if ok {
			for k, v := range rdnsMap(attrs) {
				out[k] = v
			}
		}
	})
	return out
}
