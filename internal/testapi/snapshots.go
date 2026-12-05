// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package testapi

import (
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"time"
)

// Snapshots and tasks like RootserverSnapshotController and
// RootserverController::tasks:
//
//   - GET    /rootserver/{id}/snapshots         [{name, description, created_at, has_ram_state, parent}], meta {limit, used}
//   - POST   /rootserver/{id}/snapshots         {name, description} → 202 {task_id}; 409 ACTION_PENDING while a task
//     runs; 422 SNAPSHOT_LIMIT_REACHED; 422 VALIDATION_ERROR
//   - DELETE /rootserver/{id}/snapshots/{name}  → 202 {task_id}; 409 ACTION_PENDING; 422 SNAPSHOT_NOT_FOUND
//   - GET    /rootserver/{id}/tasks             the last 25 tasks [{id, type, state, after, created_at, updated_at}], newest first
//
// Mutations are asynchronous: a task (snapshot_create / snapshot_delete)
// starts "running" and finishes after State.SnapshotTaskTicks reads of the
// snapshot list or the task list; only then does the snapshot appear or
// vanish. The task ends in State.SnapshotTaskOutcome ("OK" by default; any
// other value is a failed task and leaves the snapshots unchanged).
func init() {
	register(func(s *Server) {
		s.Handle(http.MethodGet, "/rootserver/{id}/snapshots", handleListSnapshots)
		s.Handle(http.MethodPost, "/rootserver/{id}/snapshots", handleCreateSnapshot)
		s.Handle(http.MethodDelete, "/rootserver/{id}/snapshots/{name}", handleDeleteSnapshot)
		s.Handle(http.MethodGet, "/rootserver/{id}/tasks", handleListTasks)
	})
}

var snapshotName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// mockTask is one vServer task of the mock.
type mockTask struct {
	ID        int64
	Type      string
	State     string
	ticksLeft int
	apply     func()
	CreatedAt string
}

func serverTasks(attrs map[string]any) []*mockTask {
	t, _ := attrs["tasks"].([]*mockTask)
	return t
}

func serverSnapshots(attrs map[string]any) []map[string]any {
	s, _ := attrs["snapshots"].([]map[string]any)
	return s
}

// tick advances every running task of the server by one read.
func (st *State) tick(attrs map[string]any) {
	for _, t := range serverTasks(attrs) {
		if t.State != "running" {
			continue
		}
		t.ticksLeft--
		if t.ticksLeft > 0 {
			continue
		}
		t.State = st.SnapshotTaskOutcome
		if t.State == "" {
			t.State = "OK"
		}
		if t.State == "OK" && t.apply != nil {
			t.apply()
		}
	}
}

func taskRunning(attrs map[string]any) bool {
	for _, t := range serverTasks(attrs) {
		if t.State == "running" {
			return true
		}
	}
	return false
}

func (st *State) startTask(attrs map[string]any, typ string, apply func()) string {
	ticks := st.SnapshotTaskTicks
	if ticks <= 0 {
		ticks = 1
	}
	t := &mockTask{ID: st.NextID(), Type: typ, State: "running", ticksLeft: ticks, apply: apply, CreatedAt: nowRFC3339()}
	attrs["tasks"] = append(serverTasks(attrs), t)
	return fmt.Sprintf("UPID:node1:%08X:%s", t.ID, typ)
}

func snapshotLimit(attrs map[string]any) int {
	if n, ok := attrs["snapshot_limit"].(int); ok {
		return n
	}
	return 3
}

func handleListSnapshots(st *State, r *Request) Response {
	attrs, ok := st.anyServer(r)
	if !ok {
		return abort404()
	}
	if suspended, _ := attrs["suspended"].(bool); suspended {
		return Fail(http.StatusUnprocessableEntity, "SERVER_SUSPENDED", "The server is suspended.", nil)
	}
	st.tick(attrs)
	list := serverSnapshots(attrs)
	out := make([]any, 0, len(list))
	for _, s := range list {
		out = append(out, s)
	}
	return Response{Status: http.StatusOK, Body: map[string]any{
		"success": true,
		"result":  out,
		"meta":    map[string]any{"limit": snapshotLimit(attrs), "used": len(list)},
	}}
}

func handleCreateSnapshot(st *State, r *Request) Response {
	attrs, ok := st.anyServer(r)
	if !ok {
		return abort404()
	}
	body := r.BodyMap()
	name, _ := body["name"].(string)
	if !snapshotName.MatchString(name) || len(name) > 40 {
		return Fail(http.StatusUnprocessableEntity, "VALIDATION_ERROR", "The name may only contain letters, numbers, dashes and underscores.",
			map[string]any{"details": map[string]any{"name": []any{"invalid"}}})
	}
	if taskRunning(attrs) {
		st.tick(attrs) // time passes for the running task, also while a client retries
		return Fail(http.StatusConflict, "ACTION_PENDING", "An action is already running on the server.", nil)
	}
	list := serverSnapshots(attrs)
	if len(list) >= snapshotLimit(attrs) {
		return Fail(http.StatusUnprocessableEntity, "SNAPSHOT_LIMIT_REACHED", fmt.Sprintf("At most %d snapshots.", snapshotLimit(attrs)), nil)
	}
	for _, s := range list {
		if s["name"] == name {
			return Fail(http.StatusBadGateway, "PROVIDER_UNAVAILABLE", "Snapshot failed.", nil)
		}
	}
	var parent any
	if len(list) > 0 {
		parent = list[len(list)-1]["name"]
	}
	desc := body["description"]
	upid := st.startTask(attrs, "snapshot_create", func() {
		var d any
		if s, _ := desc.(string); s != "" {
			d = s + "\n" // Proxmox keeps a trailing newline on descriptions
		}
		attrs["snapshots"] = append(serverSnapshots(attrs), map[string]any{
			"name":          name,
			"description":   d,
			"created_at":    time.Now().UTC().Format(time.RFC3339),
			"has_ram_state": false,
			"parent":        parent,
		})
	})
	return Response{Status: http.StatusAccepted, Body: successEnvelope{Success: true, Result: map[string]any{"task_id": upid}}}
}

func handleDeleteSnapshot(st *State, r *Request) Response {
	attrs, ok := st.anyServer(r)
	if !ok {
		return abort404()
	}
	if taskRunning(attrs) {
		st.tick(attrs) // time passes for the running task, also while a client retries
		return Fail(http.StatusConflict, "ACTION_PENDING", "An action is already running on the server.", nil)
	}
	name := r.Param("name")
	found := false
	for _, s := range serverSnapshots(attrs) {
		if s["name"] == name {
			found = true
		}
	}
	if !found {
		return Fail(http.StatusUnprocessableEntity, "SNAPSHOT_NOT_FOUND", "Snapshot not found.", nil)
	}
	upid := st.startTask(attrs, "snapshot_delete", func() {
		var keep []map[string]any
		for _, s := range serverSnapshots(attrs) {
			if s["name"] != name {
				keep = append(keep, s)
			}
		}
		attrs["snapshots"] = keep
	})
	return Response{Status: http.StatusAccepted, Body: successEnvelope{Success: true, Result: map[string]any{"task_id": upid}}}
}

func handleListTasks(st *State, r *Request) Response {
	attrs, ok := st.anyServer(r)
	if !ok {
		return abort404()
	}
	st.tick(attrs)
	tasks := append([]*mockTask(nil), serverTasks(attrs)...)
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID > tasks[j].ID })
	if len(tasks) > 25 {
		tasks = tasks[:25]
	}
	out := make([]any, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, map[string]any{
			"id": t.ID, "type": t.Type, "state": t.State, "after": nil,
			"created_at": t.CreatedAt, "updated_at": t.CreatedAt,
		})
	}
	return OK(out)
}

// Snapshots returns the names of a server's snapshots.
func (s *Server) Snapshots(serverID int64) []string {
	var names []string
	s.With(func(st *State) {
		attrs, ok := st.Resource(ResourceCloudServer, serverID)
		if !ok {
			attrs, ok = st.Resource(ResourceRootserver, serverID)
		}
		if !ok {
			return
		}
		for _, snap := range serverSnapshots(attrs) {
			names = append(names, asString(snap["name"]))
		}
	})
	return names
}

// StartServerTask adds a running task of another kind to a server (e.g. a
// backup), finishing after ticks reads — snapshot writes answer ACTION_PENDING meanwhile.
func (s *Server) StartServerTask(serverID int64, typ string, ticks int) {
	s.With(func(st *State) {
		attrs, ok := st.Resource(ResourceCloudServer, serverID)
		if !ok {
			return
		}
		t := &mockTask{ID: st.NextID(), Type: typ, State: "running", ticksLeft: ticks, CreatedAt: nowRFC3339()}
		attrs["tasks"] = append(serverTasks(attrs), t)
	})
}
