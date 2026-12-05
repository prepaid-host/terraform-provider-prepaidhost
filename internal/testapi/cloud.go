// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package testapi

import (
	"net/http"
	"sort"
	"strconv"
	"time"
)

// ResourceCloudServer is the State.Resources type of cloud servers.
const ResourceCloudServer = "cloud_server"

// cloudPlans mirrors a part of config/cloud.php (monthly price = cap, gross).
var cloudPlans = map[string]map[string]any{
	"cs1": {"family": "s", "cores": 1, "memory_gb": 2, "disk_gb": 40, "price_monthly": 3.99},
	"cs2": {"family": "s", "cores": 2, "memory_gb": 4, "disk_gb": 60, "price_monthly": 5.79},
	"cm1": {"family": "m", "cores": 2, "memory_gb": 8, "disk_gb": 80, "price_monthly": 8.99},
}

// cloudCapHours is cloud.cap_hours: hourly price = monthly price / 672.
const cloudCapHours = 672

// CloudImages is GET /cloud/images (the selectable vServer templates).
var CloudImages = []map[string]any{
	{"id": 72, "name": "Debian 12", "os_family": "linux"},
	{"id": 73, "name": "Debian 13", "os_family": "linux"},
	{"id": 80, "name": "Ubuntu 24.04", "os_family": "linux"},
	{"id": 90, "name": "Windows Server 2022", "os_family": "windows"},
}

func cloudHourly(monthly float64) float64 {
	return float64(int(monthly/cloudCapHours*10000+0.5)) / 10000
}

// Cloud servers like the API: POST /cloud/servers (Idempotency-Key header as
// client reference), GET/PATCH/DELETE /cloud/servers/{id}. A new server
// answers "provisioning" for CloudProvisionPolls reads, then "running".
func init() {
	register(func(s *Server) {
		s.Handle(http.MethodGet, "/cloud/server-types", handleCloudServerTypes)
		s.Handle(http.MethodGet, "/cloud/locations", handleCloudLocations)
		s.Handle(http.MethodGet, "/cloud/images", func(*State, *Request) Response { return OK(CloudImages) })
		s.Handle(http.MethodGet, "/cloud/usage", handleCloudUsage)
		s.Handle(http.MethodGet, "/cloud/servers", handleListCloudServers)
		s.Handle(http.MethodPost, "/cloud/servers", handleCreateCloudServer)
		s.Handle(http.MethodGet, "/cloud/servers/{id}", handleGetCloudServer)
		s.Handle(http.MethodPatch, "/cloud/servers/{id}", handleUpdateCloudServer)
		s.Handle(http.MethodDelete, "/cloud/servers/{id}", handleDeleteCloudServer)
		s.Handle(http.MethodPost, "/cloud/servers/{id}/resize", handleResizeCloudServer)
	})
}

func presentCloudServer(attrs map[string]any) map[string]any {
	plan := cloudPlans[asString(attrs["server_type"])]
	monthly, _ := plan["price_monthly"].(float64)
	status := "running"
	if polls, _ := attrs["resize_polls"].(int); polls > 0 {
		status = "stopped" // restarting after a resize
	}
	if polls, _ := attrs["provision_polls"].(int); polls > 0 {
		status = "provisioning"
	}
	// Billing starts once the installation is done.
	var billingStarted any
	if status != "provisioning" {
		billingStarted = attrs["created_at"]
	}
	return map[string]any{
		"id":                 attrs["id"],
		"name":               attrs["name"],
		"status":             status,
		"server_type":        attrs["server_type"],
		"location":           attrs["location"],
		"image_id":           attrs["image_id"],
		"cores":              plan["cores"],
		"memory_gb":          plan["memory_gb"],
		"disk_gb":            plan["disk_gb"],
		"ipv4":               []any{"203.0.113." + strconv.FormatInt(toInt(attrs["id"])%250, 10)},
		"client_reference":   attrs["client_reference"],
		"created_at":         attrs["created_at"],
		"billing_started_at": billingStarted,
		"billing": map[string]any{
			"price_hourly":      cloudHourly(monthly),
			"price_monthly_cap": monthly,
			"month":             time.Now().UTC().Format("2006-01"),
			"month_to_date":     0.0,
			"capped":            false,
			"paid_until":        attrs["created_at"],
			"currency":          "EUR",
		},
	}
}

// handleCloudServerTypes answers like the API: the plans as a list plus
// cap_hours and billing_unit_seconds in meta.
func handleCloudServerTypes(*State, *Request) Response {
	keys := make([]string, 0, len(cloudPlans))
	for k := range cloudPlans {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	types := make([]any, 0, len(keys))
	for _, k := range keys {
		p := cloudPlans[k]
		monthly, _ := p["price_monthly"].(float64)
		types = append(types, map[string]any{
			"id":            k,
			"name":          map[string]string{"cs1": "CS1", "cs2": "CS2", "cm1": "CM1"}[k],
			"family":        p["family"],
			"cores":         p["cores"],
			"memory_gb":     p["memory_gb"],
			"disk_gb":       p["disk_gb"],
			"price_monthly": p["price_monthly"],
			"price_hourly":  cloudHourly(monthly),
		})
	}
	return Response{Status: http.StatusOK, Body: map[string]any{
		"success": true,
		"result":  types,
		"meta":    map[string]any{"cap_hours": cloudCapHours, "billing_unit_seconds": 3600},
	}}
}

func handleCloudLocations(*State, *Request) Response {
	return OK([]any{map[string]any{"id": "fra1", "city": "Frankfurt am Main", "country": "DE", "datacenter": "maincubes FRA01"}})
}

// handleListCloudServers is GET /cloud/servers with the optional
// client_reference filter, ordered by id.
func handleListCloudServers(st *State, r *Request) Response {
	ref := r.URL.Query().Get("client_reference")
	out := []any{}
	for _, id := range st.ResourceIDs(ResourceCloudServer) {
		attrs, _ := st.Resource(ResourceCloudServer, id)
		if ref != "" && attrs["client_reference"] != ref {
			continue
		}
		out = append(out, presentCloudServer(attrs))
	}
	return OK(out)
}

// handleCloudUsage is GET /cloud/usage: balance, the hourly cost of all
// cloud servers and how many hours the balance lasts (null without servers).
func handleCloudUsage(st *State, _ *Request) Response {
	burn := 0.0
	ids := st.ResourceIDs(ResourceCloudServer)
	for _, id := range ids {
		attrs, _ := st.Resource(ResourceCloudServer, id)
		monthly, _ := cloudPlans[asString(attrs["server_type"])]["price_monthly"].(float64)
		burn += cloudHourly(monthly)
	}
	var runtime any
	if burn > 0 {
		runtime = int(st.Balance / burn)
	}
	return OK(map[string]any{
		"balance":       round2(st.Balance),
		"hourly_burn":   float64(int(burn*10000+0.5)) / 10000,
		"runtime_hours": runtime,
		"servers":       len(ids),
		"limits":        map[string]any{"servers": 2, "cores": 4, "memory_gb": 8},
		"currency":      "EUR",
	})
}

func handleCreateCloudServer(st *State, r *Request) Response {
	body := r.BodyMap()
	serverType, _ := body["server_type"].(string)
	if _, ok := cloudPlans[serverType]; !ok {
		return Fail(http.StatusUnprocessableEntity, "VALIDATION_ERROR", "The selected server type is invalid.",
			map[string]any{"details": map[string]any{"server_type": []any{"The selected server type is invalid."}}})
	}
	location, _ := body["location"].(string)
	if location == "" {
		location = "fra1"
	}

	reference := r.Header.Get("Idempotency-Key")
	if ref, _ := body["client_reference"].(string); ref != "" {
		reference = ref
	}
	if reference != "" {
		for _, id := range st.ResourceIDs(ResourceCloudServer) {
			attrs, _ := st.Resource(ResourceCloudServer, id)
			if attrs["client_reference"] == reference {
				return Fail(http.StatusConflict, "CLIENT_REFERENCE_IN_USE", "A cloud server already exists for this reference.",
					map[string]any{"client_reference": reference, "resource_id": id})
			}
		}
	}

	imageID, _ := body["image_id"].(float64)
	id := st.AddResource(ResourceCloudServer, map[string]any{
		"name":             body["name"],
		"server_type":      serverType,
		"location":         location,
		"image_id":         int64(imageID),
		"client_reference": reference,
		"ssh_key_ids":      body["ssh_key_ids"],
		"user_data":        body["user_data"],
		"provision_polls":  st.CloudProvisionPolls,
		"created_at":       time.Now().UTC().Format(time.RFC3339),
	})
	attrs, _ := st.Resource(ResourceCloudServer, id)
	return Created(presentCloudServer(attrs))
}

func (st *State) cloudServer(r *Request) (map[string]any, bool) {
	id, ok := r.ParamInt64("id")
	if !ok {
		return nil, false
	}
	return st.Resource(ResourceCloudServer, id)
}

func handleGetCloudServer(st *State, r *Request) Response {
	attrs, ok := st.cloudServer(r)
	if !ok {
		return Fail(http.StatusNotFound, "NOT_FOUND", "Cloud server not found.", nil)
	}
	out := presentCloudServer(attrs)
	for _, k := range []string{"provision_polls", "resize_polls"} {
		if polls, _ := attrs[k].(int); polls > 0 {
			attrs[k] = polls - 1
		}
	}
	return OK(out)
}

func handleUpdateCloudServer(st *State, r *Request) Response {
	attrs, ok := st.cloudServer(r)
	if !ok {
		return Fail(http.StatusNotFound, "NOT_FOUND", "Cloud server not found.", nil)
	}
	if name, _ := r.BodyMap()["name"].(string); name != "" {
		attrs["name"] = name
	}
	return OK(presentCloudServer(attrs))
}

func handleDeleteCloudServer(st *State, r *Request) Response {
	id, ok := r.ParamInt64("id")
	if !ok {
		return Fail(http.StatusNotFound, "NOT_FOUND", "Cloud server not found.", nil)
	}
	if _, found := st.Resource(ResourceCloudServer, id); !found {
		return Fail(http.StatusNotFound, "NOT_FOUND", "Cloud server not found.", nil)
	}
	delete(st.Resources[ResourceCloudServer], id)
	return OK(map[string]any{"id": id, "status": "deleted", "refunded": 0.0})
}

// handleResizeCloudServer is POST /cloud/servers/{id}/resize as specified:
// {"server_type"} → 200 {"success":true,"result":<server>,"meta":{"restart":true}};
// errors RESIZE_NOT_POSSIBLE (409, still installing), DISK_SHRINK (422) and
// UNKNOWN_SERVER_TYPE (422). The server answers "stopped" for one read
// (restart), then "running" with the new type.
func handleResizeCloudServer(st *State, r *Request) Response {
	attrs, ok := st.cloudServer(r)
	if !ok {
		return Fail(http.StatusNotFound, "NOT_FOUND", "Cloud server not found.", nil)
	}
	newType, _ := r.BodyMap()["server_type"].(string)
	plan, known := cloudPlans[newType]
	if !known {
		return Fail(http.StatusUnprocessableEntity, "UNKNOWN_SERVER_TYPE", "Unknown server type "+newType+".", nil)
	}
	if polls, _ := attrs["provision_polls"].(int); polls > 0 {
		return Fail(http.StatusConflict, "RESIZE_NOT_POSSIBLE", "The server is still being installed.", nil)
	}
	current := cloudPlans[asString(attrs["server_type"])]
	if toInt(plan["disk_gb"]) < toInt(current["disk_gb"]) {
		return Fail(http.StatusUnprocessableEntity, "DISK_SHRINK", "The disk of the new server type is smaller.", nil)
	}
	attrs["server_type"] = newType
	attrs["resize_polls"] = 1
	return Response{Status: http.StatusOK, Body: map[string]any{
		"success": true,
		"result":  presentCloudServer(attrs),
		"meta":    map[string]any{"restart": true},
	}}
}

// asString returns v if it is a string, "" otherwise.
func asString(v any) string {
	s, _ := v.(string)
	return s
}
