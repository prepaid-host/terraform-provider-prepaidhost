// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

var (
	_ resource.Resource                = &cloudServerResource{}
	_ resource.ResourceWithConfigure   = &cloudServerResource{}
	_ resource.ResourceWithImportState = &cloudServerResource{}
)

// cloudCreateTimeout is how long Create waits for the installation.
const cloudCreateTimeout = 30 * time.Minute

// NewCloudServerResource returns the prepaidhost_cloud_server resource.
func NewCloudServerResource() resource.Resource { return &cloudServerResource{} }

type cloudServerResource struct {
	client *client.Client
}

type cloudServerModel struct {
	ID              types.String  `tfsdk:"id"`
	Name            types.String  `tfsdk:"name"`
	ServerType      types.String  `tfsdk:"server_type"`
	Location        types.String  `tfsdk:"location"`
	ImageID         types.Int64   `tfsdk:"image_id"`
	SSHKeyIDs       types.Set     `tfsdk:"ssh_key_ids"`
	UserData        types.String  `tfsdk:"user_data"`
	Status          types.String  `tfsdk:"status"`
	IPv4            types.List    `tfsdk:"ipv4"`
	Cores           types.Int64   `tfsdk:"cores"`
	MemoryGB        types.Int64   `tfsdk:"memory_gb"`
	DiskGB          types.Int64   `tfsdk:"disk_gb"`
	PriceHourly     types.Float64 `tfsdk:"price_hourly"`
	PriceMonthlyCap types.Float64 `tfsdk:"price_monthly_cap"`
	CreatedAt       types.String  `tfsdk:"created_at"`
}

// cloudServerAPI is GET /cloud/servers/{id} (and the POST/PATCH answers).
type cloudServerAPI struct {
	ID         int64    `json:"id"`
	Name       *string  `json:"name"`
	Status     string   `json:"status"`
	ServerType string   `json:"server_type"`
	Location   string   `json:"location"`
	ImageID    *int64   `json:"image_id"`
	Cores      int64    `json:"cores"`
	MemoryGB   int64    `json:"memory_gb"`
	DiskGB     int64    `json:"disk_gb"`
	IPv4       []string `json:"ipv4"`
	CreatedAt  string   `json:"created_at"`
	Billing    struct {
		PriceHourly     float64 `json:"price_hourly"`
		PriceMonthlyCap float64 `json:"price_monthly_cap"`
	} `json:"billing"`
}

func (r *cloudServerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_server"
}

func (r *cloudServerResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replaceStr := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keepStr := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}

	resp.Schema = schema.Schema{
		MarkdownDescription: "A cloud server: a KVM server billed **per started hour** from the prepaid balance " +
			"(hourly price = monthly price / 672, never more than the monthly price per calendar month).\n\n" +
			"`terraform apply` creates the server and waits until it is installed; billing starts then. " +
			"`terraform destroy` **deletes the server immediately**; billing ends with the current hour — " +
			"unlike `prepaidhost_vserver`, which only switches off auto-renewal.\n\n" +
			"Creating needs a Bearer token with the `cloud:write` scope and consent to the order terms; reading needs `cloud:read`. " +
			"Power, snapshots, firewall and reverse DNS use the root server endpoints with the same id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Server id (the same id the root server endpoints use).",
				Computed:            true,
				PlanModifiers:       keepStr,
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Host name / display name: letters, digits and hyphens, max. 63 characters. Changing it renames the server in place.",
				Optional:            true,
			},
			"server_type": schema.StringAttribute{
				MarkdownDescription: "Server type, e.g. `cs2` (2 vCPU / 4 GB) or `cm2` (4 vCPU / 16 GB). See `GET /api/cloud/server-types`. Changing it replaces the server.",
				Required:            true,
				PlanModifiers:       replaceStr,
			},
			"location": schema.StringAttribute{
				MarkdownDescription: "Location. Defaults to `fra1` (Frankfurt). Changing it replaces the server.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("fra1"),
				PlanModifiers:       replaceStr,
			},
			"image_id": schema.Int64Attribute{
				MarkdownDescription: "Operating system image (template id from `GET /api/cloud/images`). Changing it replaces the server.",
				Required:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"ssh_key_ids": schema.SetAttribute{
				MarkdownDescription: "Ids of SSH keys from the account (`prepaidhost_ssh_key`) to install. Changing them replaces the server.",
				ElementType:         types.Int64Type,
				Optional:            true,
				PlanModifiers:       []planmodifier.Set{setplanmodifier.RequiresReplace()},
			},
			"user_data": schema.StringAttribute{
				MarkdownDescription: "cloud-init user data (`#cloud-config` or a script, plain or base64, max. 32 KB), run once on the first boot. " +
					"The API never returns it. Changing it replaces the server.",
				Optional:      true,
				Sensitive:     true,
				PlanModifiers: replaceStr,
			},
			"status": schema.StringAttribute{
				MarkdownDescription: "`provisioning`, `running`, `stopped` (still billed), `suspended` (stopped because the balance ran out) or `deleted`.",
				Computed:            true,
			},
			"ipv4": schema.ListAttribute{
				MarkdownDescription: "Public IPv4 addresses.",
				ElementType:         types.StringType,
				Computed:            true,
				PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			"cores":     schema.Int64Attribute{MarkdownDescription: "vCPUs of the server type.", Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"memory_gb": schema.Int64Attribute{MarkdownDescription: "RAM in GB.", Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"disk_gb":   schema.Int64Attribute{MarkdownDescription: "NVMe disk in GB.", Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}},
			"price_hourly": schema.Float64Attribute{
				MarkdownDescription: "Gross price per hour in EUR.",
				Computed:            true,
			},
			"price_monthly_cap": schema.Float64Attribute{
				MarkdownDescription: "Gross monthly price in EUR — the most this server costs in a calendar month.",
				Computed:            true,
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "When the server was ordered (RFC 3339).",
				Computed:            true,
				PlanModifiers:       keepStr,
			},
		},
	}
}

func (r *cloudServerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("Expected *client.Client, got %T.", req.ProviderData))
		return
	}
	r.client = c
}

// fromAPI copies what the API returns. name, user_data and ssh_key_ids stay as
// configured: the API does not return the last two, and an unset name reads
// back as null.
func (m *cloudServerModel) fromAPI(s cloudServerAPI) {
	m.ID = types.StringValue(strconv.FormatInt(s.ID, 10))
	if s.Name != nil && *s.Name != "" {
		m.Name = types.StringValue(*s.Name)
	} else if !m.Name.IsNull() {
		m.Name = types.StringNull()
	}
	m.ServerType = types.StringValue(s.ServerType)
	m.Location = types.StringValue(s.Location)
	if s.ImageID != nil {
		m.ImageID = types.Int64Value(*s.ImageID)
	}
	m.Status = types.StringValue(s.Status)
	ips := make([]attr.Value, 0, len(s.IPv4))
	for _, ip := range s.IPv4 {
		ips = append(ips, types.StringValue(ip))
	}
	m.IPv4 = types.ListValueMust(types.StringType, ips)
	m.Cores = types.Int64Value(s.Cores)
	m.MemoryGB = types.Int64Value(s.MemoryGB)
	m.DiskGB = types.Int64Value(s.DiskGB)
	m.PriceHourly = types.Float64Value(s.Billing.PriceHourly)
	m.PriceMonthlyCap = types.Float64Value(s.Billing.PriceMonthlyCap)
	m.CreatedAt = types.StringValue(s.CreatedAt)
}

// cloudIdempotencyKey is a fresh key per Create. The client resends it on its own
// retries, so a POST that timed out after the server was created finds that
// server (409 CLIENT_REFERENCE_IN_USE) instead of buying a second one.
func cloudIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "tf-" + hex.EncodeToString(b)
}

func (r *cloudServerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan cloudServerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	body := map[string]any{
		"server_type": plan.ServerType.ValueString(),
		"location":    plan.Location.ValueString(),
		"image_id":    plan.ImageID.ValueInt64(),
	}
	if !plan.Name.IsNull() && !plan.Name.IsUnknown() {
		body["name"] = plan.Name.ValueString()
	}
	if !plan.UserData.IsNull() && !plan.UserData.IsUnknown() {
		body["user_data"] = plan.UserData.ValueString()
	}
	if !plan.SSHKeyIDs.IsNull() && !plan.SSHKeyIDs.IsUnknown() {
		var ids []int64
		resp.Diagnostics.Append(plan.SSHKeyIDs.ElementsAs(ctx, &ids, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		body["ssh_key_ids"] = ids
	}

	var created cloudServerAPI
	err := r.client.Do(ctx, http.MethodPost, "/cloud/servers", body, &created, map[string]string{"Idempotency-Key": cloudIdempotencyKey()})
	if err != nil {
		var apiErr *client.APIError
		id, adopted := int64(0), false
		if errors.As(err, &apiErr) && apiErr.Code == client.CodeClientReferenceInUse {
			id, adopted = apiErr.Int64("resource_id")
		}
		if !adopted {
			addAPIError(&resp.Diagnostics, "Could not create the cloud server", err)
			return
		}
		created.ID = id
	}

	// Save the id right away: if the wait below fails, the next apply knows the server.
	plan.ID = types.StringValue(strconv.FormatInt(created.ID, 10))
	plan.fillUnknown()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)

	server, err := r.waitInstalled(ctx, created.ID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "The cloud server was created but did not finish installing", err)
		return
	}
	plan.fromAPI(*server)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// fillUnknown nulls the computed values that are still unknown, so a partial
// state can be saved.
func (m *cloudServerModel) fillUnknown() {
	if m.Status.IsUnknown() {
		m.Status = types.StringValue("provisioning")
	}
	if m.IPv4.IsUnknown() {
		m.IPv4 = types.ListValueMust(types.StringType, nil)
	}
	for _, v := range []*types.Int64{&m.Cores, &m.MemoryGB, &m.DiskGB} {
		if v.IsUnknown() {
			*v = types.Int64Null()
		}
	}
	for _, v := range []*types.Float64{&m.PriceHourly, &m.PriceMonthlyCap} {
		if v.IsUnknown() {
			*v = types.Float64Null()
		}
	}
	if m.CreatedAt.IsUnknown() {
		m.CreatedAt = types.StringNull()
	}
}

// waitInstalled polls GET /cloud/servers/{id} until the server left "provisioning".
func (r *cloudServerResource) waitInstalled(ctx context.Context, id int64) (*cloudServerAPI, error) {
	deadline := time.Now().Add(cloudCreateTimeout)
	for {
		server, err := r.get(ctx, id)
		if err != nil {
			return nil, err
		}
		if server.Status != "provisioning" {
			return server, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("still installing after %s", cloudCreateTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(r.client.PollInterval()):
		}
	}
}

func (r *cloudServerResource) get(ctx context.Context, id int64) (*cloudServerAPI, error) {
	var server cloudServerAPI
	if err := r.client.Do(ctx, http.MethodGet, "/cloud/servers/"+strconv.FormatInt(id, 10), nil, &server, nil); err != nil {
		return nil, err
	}
	return &server, nil
}

func (r *cloudServerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state cloudServerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := strconv.ParseInt(state.ID.ValueString(), 10, 64)
	if err != nil {
		resp.State.RemoveResource(ctx)
		return
	}

	server, err := r.get(ctx, id)
	if err != nil {
		if client.IsNotFound(err) {
			// Deleted outside Terraform (or by the expiry lifecycle after the balance ran out).
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIError(&resp.Diagnostics, "Could not read the cloud server", err)
		return
	}
	state.fromAPI(*server)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only renames: every other argument replaces the server.
func (r *cloudServerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state cloudServerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	plan.ID = state.ID
	if !plan.Name.Equal(state.Name) && !plan.Name.IsNull() {
		var server cloudServerAPI
		if err := r.client.Do(ctx, http.MethodPatch, "/cloud/servers/"+state.ID.ValueString(), map[string]any{"name": plan.Name.ValueString()}, &server, nil); err != nil {
			addAPIError(&resp.Diagnostics, "Could not rename the cloud server", err)
			return
		}
		plan.fromAPI(server)
	} else {
		id, _ := strconv.ParseInt(state.ID.ValueString(), 10, 64)
		server, err := r.get(ctx, id)
		if err != nil {
			addAPIError(&resp.Diagnostics, "Could not read the cloud server", err)
			return
		}
		plan.fromAPI(*server)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete removes the server right away; the API keeps the started hour billed and refunds prepaid hours not yet started.
func (r *cloudServerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state cloudServerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.Do(ctx, http.MethodDelete, "/cloud/servers/"+state.ID.ValueString(), nil, nil, nil)
	if err != nil && !client.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Could not delete the cloud server", err)
	}
}

func (r *cloudServerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid cloud server id", fmt.Sprintf("The import id must be the numeric server id, got %q.", req.ID))
		return
	}
	if _, err := r.get(ctx, id); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the cloud server", err)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("location"), "fra1")...)
}
