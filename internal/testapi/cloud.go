// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package testapi

import (
	"net/http"
	"strconv"
	"time"
)

// ResourceCloudServer is the State.Resources type of cloud servers.
const ResourceCloudServer = "cloud_server"

// cloudPlans mirrors a part of config/cloud.php (monthly price = cap, gross).
var cloudPlans = map[string]map[string]any{
	"cs1": {"cores": 1, "memory_gb": 2, "disk_gb": 40, "price_monthly": 3.99},
	"cs2": {"cores": 2, "memory_gb": 4, "disk_gb": 60, "price_monthly": 5.79},
	"cm1": {"cores": 2, "memory_gb": 8, "disk_gb": 80, "price_monthly": 8.99},
}

// Cloud servers like the API: POST /cloud/servers (Idempotency-Key header as
// client reference), GET/PATCH/DELETE /cloud/servers/{id}. A new server
// answers "provisioning" for CloudProvisionPolls reads, then "running".
func init() {
	register(func(s *Server) {
		s.Handle(http.MethodPost, "/cloud/servers", handleCreateCloudServer)
		s.Handle(http.MethodGet, "/cloud/servers/{id}", handleGetCloudServer)
		s.Handle(http.MethodPatch, "/cloud/servers/{id}", handleUpdateCloudServer)
		s.Handle(http.MethodDelete, "/cloud/servers/{id}", handleDeleteCloudServer)
	})
}

func presentCloudServer(attrs map[string]any) map[string]any {
	plan := cloudPlans[attrs["server_type"].(string)]
	monthly := plan["price_monthly"].(float64)
	status := "running"
	if polls, _ := attrs["provision_polls"].(int); polls > 0 {
		status = "provisioning"
	}
	return map[string]any{
		"id":               attrs["id"],
		"name":             attrs["name"],
		"status":           status,
		"server_type":      attrs["server_type"],
		"location":         attrs["location"],
		"image_id":         attrs["image_id"],
		"cores":            plan["cores"],
		"memory_gb":        plan["memory_gb"],
		"disk_gb":          plan["disk_gb"],
		"ipv4":             []any{"203.0.113." + strconv.FormatInt(attrs["id"].(int64)%250, 10)},
		"client_reference": attrs["client_reference"],
		"created_at":       attrs["created_at"],
		"billing": map[string]any{
			"price_hourly":      float64(int(monthly/672*10000+0.5)) / 10000,
			"price_monthly_cap": monthly,
			"month_to_date":     0.0,
			"capped":            false,
			"currency":          "EUR",
		},
	}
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
	if polls, _ := attrs["provision_polls"].(int); polls > 0 {
		attrs["provision_polls"] = polls - 1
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
