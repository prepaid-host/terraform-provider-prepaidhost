// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = &rdnsResource{}
	_ resource.ResourceWithImportState = &rdnsResource{}
)

// defaultPTR is what an IPv4 address without an own PTR record points to
// (Ipv4ReverseDnsService::DEFAULT_PTR). DELETE resets an IPv4 address to it.
const defaultPTR = "ip.rdns.prepaid-host.com"

// ptrHostnamePattern is the hostname rule of the API (SetRdnsRequest), without
// the trailing dot the API would strip anyway.
var ptrHostnamePattern = regexp.MustCompile(`^(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`)

// NewRdnsResource returns the prepaidhost_rdns resource.
func NewRdnsResource() resource.Resource { return &rdnsResource{} }

type rdnsResource struct{ client *client.Client }

type rdnsModel struct {
	ID       types.String `tfsdk:"id"`
	ServerID types.Int64  `tfsdk:"server_id"`
	Address  types.String `tfsdk:"address"`
	Hostname types.String `tfsdk:"hostname"`
	Family   types.String `tfsdk:"family"`
}

// rdnsEntry is one entry of GET /rootserver/{id}/rdns.
type rdnsEntry struct {
	Address  *string `json:"address"`
	Family   string  `json:"family"`
	Hostname *string `json:"hostname"`
	Error    *string `json:"error"`
}

func (r *rdnsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_rdns"
}

func (r *rdnsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The reverse DNS (PTR) record of one address of a cloud server or root server " +
			"(`/rootserver/{id}/rdns`). IPv4 addresses must be assigned to the server, IPv6 addresses must lie in its /64 prefix.\n\n" +
			"`destroy` resets an IPv4 address to the platform default `" + defaultPTR + "` and removes an IPv6 record.\n\n" +
			"**IPv6 drift detection is limited:** the API currently lists IPv6 records without their address, so a changed or " +
			"removed IPv6 record is only noticed when the API returns the address. IPv4 records are always checked.\n\n" +
			"Import with `server_id/address`, e.g. `terraform import prepaidhost_rdns.mail 12345/203.0.113.10`.\n\n" +
			"Needs a token with the scopes `rootserver:network:read` and `rootserver:network:write`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`server_id/address`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"server_id": schema.Int64Attribute{
				MarkdownDescription: "Id of the cloud server (`prepaidhost_cloud_server.<name>.id`) or root server. Changing it replaces the record.",
				Required:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(1)},
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"address": schema.StringAttribute{
				MarkdownDescription: "IPv4 or IPv6 address of the server. Changing it replaces the record.",
				Required:            true,
				Validators:          []validator.String{ipAddressValidator{}},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"hostname": schema.StringAttribute{
				MarkdownDescription: "Host name the address points to, without trailing dot, e.g. `mail.example.com`. Changed in place.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 253),
					stringvalidator.RegexMatches(ptrHostnamePattern, "must be a fully qualified host name without trailing dot"),
					ptrHostnameValidator{},
				},
			},
			"family": schema.StringAttribute{
				MarkdownDescription: "`ipv4` or `ipv6`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// ipAddressValidator accepts an IPv4 or IPv6 address (no prefix length, no zone).
type ipAddressValidator struct{}

func (ipAddressValidator) Description(context.Context) string {
	return "must be an IPv4 or IPv6 address"
}
func (v ipAddressValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (ipAddressValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	a, err := netip.ParseAddr(req.ConfigValue.ValueString())
	if err != nil || a.Zone() != "" || a.Is4In6() {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid IP address",
			fmt.Sprintf("%q is not an IPv4 or IPv6 address.", req.ConfigValue.ValueString()))
	}
}

// ptrHostnameValidator rejects what the API accepts but makes no sense as a
// managed PTR: an address as host name (the API refuses it) and the platform
// default (that is the record without a resource).
type ptrHostnameValidator struct{}

func (ptrHostnameValidator) Description(context.Context) string {
	return "must not be an IP address or the platform default " + defaultPTR
}
func (v ptrHostnameValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (ptrHostnameValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	v := req.ConfigValue.ValueString()
	if _, err := netip.ParseAddr(v); err == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid host name", "A PTR record must point to a host name, not to an address.")
	}
	if strings.EqualFold(v, defaultPTR) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid host name",
			defaultPTR+" is the platform default; remove the prepaidhost_rdns resource instead.")
	}
}

func (r *rdnsResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = resourceClient(req, &resp.Diagnostics)
}

// resourceClient is the Configure of the newer resources.
func resourceClient(req resource.ConfigureRequest, diags *diag.Diagnostics) *client.Client {
	if req.ProviderData == nil {
		return nil
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("Expected *client.Client, got %T.", req.ProviderData))
		return nil
	}
	return c
}

func rdnsPath(serverID int64) string {
	return "/rootserver/" + strconv.FormatInt(serverID, 10) + "/rdns"
}

func familyOf(address string) string {
	if a, err := netip.ParseAddr(address); err == nil && a.Is6() {
		return "ipv6"
	}
	return "ipv4"
}

func (r *rdnsResource) set(ctx context.Context, m *rdnsModel) error {
	return r.client.Do(client.AllowThrottleRetry(ctx), http.MethodPut, rdnsPath(m.ServerID.ValueInt64()),
		map[string]string{"address": m.Address.ValueString(), "hostname": m.Hostname.ValueString()}, nil, nil)
}

func (r *rdnsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan rdnsModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &plan); err != nil {
		addAPIError(&resp.Diagnostics, "Could not set the reverse DNS record", err)
		return
	}
	plan.ID = types.StringValue(strconv.FormatInt(plan.ServerID.ValueInt64(), 10) + "/" + plan.Address.ValueString())
	plan.Family = types.StringValue(familyOf(plan.Address.ValueString()))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// findRdns looks the address up in the listing. found=false with
// verifiable=false means the listing cannot tell (IPv6 entries without
// address, or no IPv6 entries at all, which the API also answers when the
// IPv6 zone could not be read).
func findRdns(entries []rdnsEntry, address string) (entry rdnsEntry, found, verifiable bool) {
	want, err := netip.ParseAddr(address)
	if err != nil {
		return rdnsEntry{}, false, true
	}
	v6WithoutAddress := false
	for _, e := range entries {
		if e.Address == nil {
			if e.Family == "ipv6" {
				v6WithoutAddress = true
			}
			continue
		}
		got, err := netip.ParseAddr(*e.Address)
		if err == nil && got == want {
			return e, true, true
		}
	}
	if want.Is4() {
		return rdnsEntry{}, false, true
	}
	return rdnsEntry{}, false, !v6WithoutAddress && hasFamily(entries, "ipv6")
}

func hasFamily(entries []rdnsEntry, family string) bool {
	for _, e := range entries {
		if e.Family == family {
			return true
		}
	}
	return false
}

func (r *rdnsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state rdnsModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var entries []rdnsEntry
	if err := r.client.Do(ctx, http.MethodGet, rdnsPath(state.ServerID.ValueInt64()), nil, &entries, nil); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIError(&resp.Diagnostics, "Could not read the reverse DNS records", err)
		return
	}

	entry, found, verifiable := findRdns(entries, state.Address.ValueString())
	switch {
	case found && entry.Error != nil:
		resp.Diagnostics.AddWarning("Reverse DNS record not readable",
			fmt.Sprintf("The PTR record of %s could not be read (%s); the state is kept as it is.", state.Address.ValueString(), *entry.Error))
	case found:
		host := ""
		if entry.Hostname != nil {
			host = strings.TrimSuffix(*entry.Hostname, ".")
		}
		if host == "" || (entry.Family == "ipv4" && strings.EqualFold(host, defaultPTR)) {
			// Reset to the default outside Terraform: the record is gone.
			resp.State.RemoveResource(ctx)
			return
		}
		if !strings.EqualFold(host, state.Hostname.ValueString()) {
			state.Hostname = types.StringValue(host)
		}
	case verifiable:
		// The address is no longer on the server (or its IPv6 record is gone).
		resp.State.RemoveResource(ctx)
		return
	}
	state.Family = types.StringValue(familyOf(state.Address.ValueString()))
	if state.ID.IsNull() || state.ID.ValueString() == "" {
		state.ID = types.StringValue(strconv.FormatInt(state.ServerID.ValueInt64(), 10) + "/" + state.Address.ValueString())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *rdnsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state rdnsModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &plan); err != nil {
		addAPIError(&resp.Diagnostics, "Could not set the reverse DNS record", err)
		return
	}
	plan.ID, plan.Family = state.ID, state.Family
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *rdnsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state rdnsModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.Do(client.AllowThrottleRetry(ctx), http.MethodDelete, rdnsPath(state.ServerID.ValueInt64()),
		map[string]string{"address": state.Address.ValueString()}, nil, nil)
	if err == nil || client.IsNotFound(err) || client.IsCode(err, "ADDRESS_NOT_ON_SERVER") {
		return
	}
	addAPIError(&resp.Diagnostics, "Could not remove the reverse DNS record", err)
}

func (r *rdnsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	serverPart, address, ok := strings.Cut(req.ID, "/")
	serverID, err := strconv.ParseInt(serverPart, 10, 64)
	if !ok || err != nil || serverID < 1 {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Expected server_id/address, e.g. 12345/203.0.113.10, got %q.", req.ID))
		return
	}
	if _, err := netip.ParseAddr(address); err != nil {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("%q is not an IP address.", address))
		return
	}

	var entries []rdnsEntry
	if err := r.client.Do(ctx, http.MethodGet, rdnsPath(serverID), nil, &entries, nil); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the reverse DNS records", err)
		return
	}
	entry, found, _ := findRdns(entries, address)
	if !found || entry.Hostname == nil {
		resp.Diagnostics.AddError("Reverse DNS record not found",
			fmt.Sprintf("Server %d lists no PTR record for %s. (IPv6 records can only be imported once the API returns their address.)", serverID, address))
		return
	}
	if entry.Family == "ipv4" && strings.EqualFold(*entry.Hostname, defaultPTR) {
		resp.Diagnostics.AddError("Reverse DNS record not set",
			fmt.Sprintf("%s points to the platform default %s; there is nothing to import.", address, defaultPTR))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &rdnsModel{
		ID:       types.StringValue(req.ID),
		ServerID: types.Int64Value(serverID),
		Address:  types.StringValue(address),
		Hostname: types.StringValue(strings.TrimSuffix(*entry.Hostname, ".")),
		Family:   types.StringValue(familyOf(address)),
	})...)
}
