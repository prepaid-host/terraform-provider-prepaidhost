// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = &snapshotResource{}
	_ resource.ResourceWithImportState = &snapshotResource{}
)

const (
	defaultSnapshotTimeout = 20 * time.Minute
	codeActionPending      = "ACTION_PENDING"
	codeSnapshotNotFound   = "SNAPSHOT_NOT_FOUND"
	codeServerSuspended    = "SERVER_SUSPENDED"
)

// snapshotNamePattern is the API's rule (alpha_dash, max. 40) in the ASCII
// form the route accepts ([A-Za-z0-9_-]+).
var snapshotNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// NewSnapshotResource returns the prepaidhost_snapshot resource.
func NewSnapshotResource() resource.Resource { return &snapshotResource{} }

type snapshotResource struct{ client *client.Client }

type snapshotModel struct {
	ID          types.String `tfsdk:"id"`
	ServerID    types.Int64  `tfsdk:"server_id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	CreatedAt   types.String `tfsdk:"created_at"`
	Parent      types.String `tfsdk:"parent"`
	Timeout     types.String `tfsdk:"timeout"`
}

// snapshotAPI is one entry of GET /rootserver/{id}/snapshots.
type snapshotAPI struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
	CreatedAt   *string `json:"created_at"`
	Parent      *string `json:"parent"`
}

// taskAPI is one entry of GET /rootserver/{id}/tasks.
type taskAPI struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	State string `json:"state"`
}

func (r *snapshotResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snapshot"
}

func (r *snapshotResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replaceStr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A disk snapshot (no RAM state) of a cloud server or root server (`/rootserver/{id}/snapshots`).\n\n" +
			"Creating and deleting run asynchronously on the hypervisor: the provider waits until the server's task has finished " +
			"and the snapshot is (no longer) listed, at most `timeout`. While another task runs on the server (an installation, " +
			"a backup, another snapshot) the API refuses with `ACTION_PENDING`; the provider waits and tries again. Several snapshots " +
			"of one server are therefore created one after another — chain them with `depends_on` to keep the order predictable.\n\n" +
			"A server holds at most a few snapshots (3 by default); more are refused with `SNAPSHOT_LIMIT_REACHED`. " +
			"Rolling back to a snapshot is deliberately not offered by the provider — it discards all changes since the snapshot; " +
			"use the customer panel or `POST /rootserver/{id}/snapshots/{name}/rollback`.\n\n" +
			"**Changing `name` or `description` takes a new snapshot of the current disk and deletes the old one.**\n\n" +
			"Import with `server_id/name`, e.g. `terraform import prepaidhost_snapshot.before_upgrade 12345/before-upgrade`.\n\n" +
			"Needs a token with the scopes `rootserver:snapshot:read`, `rootserver:snapshot:write` and `rootserver:read` " +
			"(task status; without it the provider only waits for the snapshot to be listed).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`server_id/name`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"server_id": schema.Int64Attribute{
				MarkdownDescription: "Id of the cloud server (`prepaidhost_cloud_server.<name>.id`) or root server. Changing it replaces the snapshot.",
				Required:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(1)},
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Snapshot name: letters, digits, `-` and `_`, max. 40 characters; unique per server.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 40),
					stringvalidator.RegexMatches(snapshotNamePattern, "may only contain letters, digits, - and _"),
				},
				PlanModifiers: replaceStr,
			},
			"description": schema.StringAttribute{
				MarkdownDescription: "Free text, max. 255 characters.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 255)},
				PlanModifiers:       replaceStr,
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "When the snapshot was taken (RFC 3339).",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"parent": schema.StringAttribute{
				MarkdownDescription: "Name of the previous snapshot in the chain; null for the first.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"timeout": schema.StringAttribute{
				MarkdownDescription: "How long create and delete may wait, including waiting for other tasks on the server " +
					"(Go duration, e.g. `20m`). Defaults to `20m`.",
				Optional:   true,
				Computed:   true,
				Default:    stringdefault.StaticString(defaultSnapshotTimeout.String()),
				Validators: []validator.String{durationValidator{}},
			},
		},
	}
}

func (r *snapshotResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = resourceClient(req, &resp.Diagnostics)
}

func (m *snapshotModel) timeout() time.Duration {
	if d, err := time.ParseDuration(m.Timeout.ValueString()); err == nil && d > 0 {
		return d
	}
	return defaultSnapshotTimeout
}

func serverPath(serverID int64, suffix string) string {
	return "/rootserver/" + strconv.FormatInt(serverID, 10) + suffix
}

func (r *snapshotResource) list(ctx context.Context, serverID int64) ([]snapshotAPI, error) {
	var out []snapshotAPI
	err := r.client.Do(ctx, http.MethodGet, serverPath(serverID, "/snapshots"), nil, &out, nil)
	return out, err
}

func findSnapshot(list []snapshotAPI, name string) *snapshotAPI {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// tasks reads the server's recent tasks; ok=false when they cannot be read
// (e.g. the token lacks rootserver:read) — the caller then relies on the
// snapshot list alone.
func (r *snapshotResource) tasks(ctx context.Context, serverID int64) ([]taskAPI, bool) {
	var out []taskAPI
	if err := r.client.Do(ctx, http.MethodGet, serverPath(serverID, "/tasks"), nil, &out, nil); err != nil {
		return nil, false
	}
	return out, true
}

// newestTask returns the newest task of typ with an id above baseline.
func newestTask(tasks []taskAPI, typ string, baseline int64) *taskAPI {
	var found *taskAPI
	for i := range tasks {
		t := &tasks[i]
		if t.Type == typ && t.ID > baseline && (found == nil || t.ID > found.ID) {
			found = t
		}
	}
	return found
}

func maxTaskID(tasks []taskAPI) int64 {
	var m int64
	for _, t := range tasks {
		m = max(m, t.ID)
	}
	return m
}

// mutate sends a snapshot write, repeating it while the server is busy with
// another task (409 ACTION_PENDING) until the deadline.
func (r *snapshotResource) mutate(ctx context.Context, method, path string, body any, deadline time.Time) error {
	for {
		err := r.client.Do(client.AllowThrottleRetry(ctx), method, path, body, nil, nil)
		if err == nil || !client.IsCode(err, codeActionPending) {
			return err
		}
		if time.Now().Add(r.client.PollInterval()).After(deadline) {
			return fmt.Errorf("another task kept running on the server: %w", err)
		}
		if err := sleepCtx(ctx, r.client.PollInterval()); err != nil {
			return err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (r *snapshotResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan snapshotModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	serverID, name := plan.ServerID.ValueInt64(), plan.Name.ValueString()
	deadline := time.Now().Add(plan.timeout())

	existing, err := r.list(ctx, serverID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not list the snapshots", err)
		return
	}
	if findSnapshot(existing, name) != nil {
		resp.Diagnostics.AddError("Snapshot already exists",
			fmt.Sprintf("Server %d already has a snapshot named %q. Import it (terraform import ... %d/%s) or choose another name.", serverID, name, serverID, name))
		return
	}
	tasks, tasksOK := r.tasks(ctx, serverID)
	baseline := maxTaskID(tasks)

	body := map[string]any{"name": name}
	if !plan.Description.IsNull() {
		body["description"] = plan.Description.ValueString()
	}
	if err := r.mutate(ctx, http.MethodPost, serverPath(serverID, "/snapshots"), body, deadline); err != nil {
		if _, isAPI := client.AsAPIError(err); isAPI || ctx.Err() != nil {
			addAPIError(&resp.Diagnostics, "Could not create the snapshot", err)
			return
		}
		// A network error: the snapshot may have been started. The wait below finds it, or times out.
	}

	// Saved before the wait: if it fails, the resource is tainted and replaced by the next apply instead of being lost.
	plan.ID = types.StringValue(strconv.FormatInt(serverID, 10) + "/" + name)
	plan.CreatedAt, plan.Parent = types.StringNull(), types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)

	snap, err := r.waitCreated(ctx, serverID, name, baseline, tasksOK, deadline)
	if err != nil {
		resp.Diagnostics.AddError("The snapshot did not finish", err.Error())
		return
	}
	plan.fromAPI(snap)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// waitCreated polls until the snapshot is listed and its snapshot_create task
// (if the task list can be read) has finished.
func (r *snapshotResource) waitCreated(ctx context.Context, serverID int64, name string, baseline int64, useTasks bool, deadline time.Time) (*snapshotAPI, error) {
	for {
		taskDone := true
		if useTasks {
			if tasks, ok := r.tasks(ctx, serverID); ok {
				if t := newestTask(tasks, "snapshot_create", baseline); t != nil {
					switch t.State {
					case "running":
						taskDone = false
					case "OK":
					default:
						return nil, fmt.Errorf("the snapshot task of server %d ended with %q", serverID, t.State)
					}
				}
			}
		}
		if taskDone {
			list, err := r.list(ctx, serverID)
			if err != nil {
				return nil, err
			}
			if s := findSnapshot(list, name); s != nil {
				return s, nil
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("snapshot %q of server %d is not ready after the timeout; raise timeout or check the server in the customer panel", name, serverID)
		}
		if err := sleepCtx(ctx, r.client.PollInterval()); err != nil {
			return nil, err
		}
	}
}

// fromAPI copies what the API returns. Proxmox keeps a trailing newline on
// descriptions; an equal description stays as configured.
func (m *snapshotModel) fromAPI(s *snapshotAPI) {
	desc := ""
	if s.Description != nil {
		desc = strings.TrimRight(*s.Description, "\r\n")
	}
	switch {
	case desc == "":
		m.Description = types.StringNull()
	case strings.TrimRight(m.Description.ValueString(), "\r\n") != desc:
		m.Description = types.StringValue(desc)
	}
	m.CreatedAt = types.StringPointerValue(s.CreatedAt)
	m.Parent = types.StringPointerValue(s.Parent)
	if s.Parent != nil && *s.Parent == "" {
		m.Parent = types.StringNull()
	}
}

func (r *snapshotResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state snapshotModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	list, err := r.list(ctx, state.ServerID.ValueInt64())
	if err != nil {
		switch {
		case client.IsNotFound(err):
			resp.State.RemoveResource(ctx)
		case client.IsCode(err, codeServerSuspended):
			resp.Diagnostics.AddWarning("Snapshots not readable",
				fmt.Sprintf("Server %d is suspended, so its snapshots cannot be read; the state is kept as it is.", state.ServerID.ValueInt64()))
		default:
			addAPIError(&resp.Diagnostics, "Could not list the snapshots", err)
		}
		return
	}
	snap := findSnapshot(list, state.Name.ValueString())
	if snap == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromAPI(snap)
	if state.Timeout.IsNull() {
		state.Timeout = types.StringValue(defaultSnapshotTimeout.String())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only changes timeout; everything else replaces the snapshot.
func (r *snapshotResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state snapshotModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.Timeout = plan.Timeout
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *snapshotResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state snapshotModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	serverID, name := state.ServerID.ValueInt64(), state.Name.ValueString()
	deadline := time.Now().Add(state.timeout())

	err := r.mutate(ctx, http.MethodDelete, serverPath(serverID, "/snapshots/"+url.PathEscape(name)), nil, deadline)
	if client.IsNotFound(err) || client.IsCode(err, codeSnapshotNotFound) {
		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not delete the snapshot", err)
		return
	}

	for {
		list, err := r.list(ctx, serverID)
		if client.IsNotFound(err) {
			return
		}
		if err != nil {
			addAPIError(&resp.Diagnostics, "Could not list the snapshots", err)
			return
		}
		if findSnapshot(list, name) == nil {
			return
		}
		if time.Now().After(deadline) {
			resp.Diagnostics.AddError("The snapshot was not deleted",
				fmt.Sprintf("Snapshot %q of server %d is still listed after the timeout; raise timeout or check the server in the customer panel.", name, serverID))
			return
		}
		if err := sleepCtx(ctx, r.client.PollInterval()); err != nil {
			resp.Diagnostics.AddError("The snapshot was not deleted", err.Error())
			return
		}
	}
}

func (r *snapshotResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	serverPart, name, ok := strings.Cut(req.ID, "/")
	serverID, err := strconv.ParseInt(serverPart, 10, 64)
	if !ok || err != nil || serverID < 1 || !snapshotNamePattern.MatchString(name) {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Expected server_id/name, e.g. 12345/before-upgrade, got %q.", req.ID))
		return
	}
	list, err := r.list(ctx, serverID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not list the snapshots", err)
		return
	}
	snap := findSnapshot(list, name)
	if snap == nil {
		resp.Diagnostics.AddError("Snapshot not found", fmt.Sprintf("Server %d has no snapshot named %q.", serverID, name))
		return
	}
	m := snapshotModel{
		ID:          types.StringValue(req.ID),
		ServerID:    types.Int64Value(serverID),
		Name:        types.StringValue(name),
		Description: types.StringNull(),
		Timeout:     types.StringValue(defaultSnapshotTimeout.String()),
	}
	m.fromAPI(snap)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
