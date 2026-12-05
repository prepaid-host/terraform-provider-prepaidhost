// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

var (
	_ resource.ResourceWithConfigure   = &firewallResource{}
	_ resource.ResourceWithImportState = &firewallResource{}
	_ resource.ResourceWithModifyPlan  = &firewallResource{}
)

// maxFirewallWriteRetries is how often a write refused because its position
// no longer pointed at the rule (404 after a concurrent change) is planned
// again before giving up.
const maxFirewallWriteRetries = 3

var (
	// firewallPortPattern is the API's port list rule (StoreFirewallRuleRequest).
	firewallPortPattern = regexp.MustCompile(`^(\d{1,5})([-:]\d{1,5})?(,(\d{1,5})([-:]\d{1,5})?)*$`)
	// noIPSet: "+name" references an IPSet, which only system rules may use.
	noIPSet = regexp.MustCompile(`^[^+]`)
)

// NewFirewallResource returns the prepaidhost_firewall resource.
func NewFirewallResource() resource.Resource { return &firewallResource{} }

type firewallResource struct{ client *client.Client }

type firewallModel struct {
	ID               types.String        `tfsdk:"id"`
	ServerID         types.Int64         `tfsdk:"server_id"`
	Rules            []firewallRuleModel `tfsdk:"rules"`
	FirewallEnabled  types.Bool          `tfsdk:"firewall_enabled"`
	PolicyIn         types.String        `tfsdk:"policy_in"`
	PolicyOut        types.String        `tfsdk:"policy_out"`
	UnsupportedRules types.Int64         `tfsdk:"unsupported_rules"`
}

type firewallRuleModel struct {
	Type    types.String `tfsdk:"type"`
	Action  types.String `tfsdk:"action"`
	Proto   types.String `tfsdk:"proto"`
	Dport   types.String `tfsdk:"dport"`
	Sport   types.String `tfsdk:"sport"`
	Source  types.String `tfsdk:"source"`
	Dest    types.String `tfsdk:"dest"`
	Comment types.String `tfsdk:"comment"`
	Enabled types.Bool   `tfsdk:"enabled"`
}

// firewallAPI is GET /rootserver/{id}/firewall. The endpoint answers in
// "data" (not the usual "result"); both are accepted.
type firewallAPI struct {
	Data   *firewallData `json:"data"`
	Result *firewallData `json:"result"`
}

type firewallData struct {
	Rules   []map[string]any `json:"rules"`
	Options map[string]any   `json:"options"`
}

type firewallState struct {
	rules   []fwRule
	options map[string]any
}

func (r *firewallResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_firewall"
}

func (r *firewallResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	optStr := func(desc string, v ...validator.String) schema.StringAttribute {
		return schema.StringAttribute{MarkdownDescription: desc, Optional: true, Validators: append([]validator.String{stringvalidator.LengthAtLeast(1)}, v...)}
	}
	ports := stringvalidator.RegexMatches(firewallPortPattern, "must be a port, a range (1000:2000 or 1000-2000) or a comma-separated list of them")
	addrs := stringvalidator.RegexMatches(noIPSet, "must be an IP address, a CIDR range or a comma-separated list of them (IPSets are reserved for system rules)")

	resp.Schema = schema.Schema{
		MarkdownDescription: "The **complete** list of firewall rules of one cloud server or root server (`/rootserver/{id}/firewall`), " +
			"in order — the first matching rule decides. The platform's own rules (anti-spoofing, the outbound mail block) are " +
			"invisible here, always stay in front and cannot be changed.\n\n" +
			"**This resource owns all customer rules of the server.** Rules that are not in `rules` — also ones added in the " +
			"customer panel — are deleted by the next apply. Creating the resource replaces the rules the server already has " +
			"(a warning says how many); `destroy` deletes all customer rules. Use one `prepaidhost_firewall` per server.\n\n" +
			"**How changes are applied.** The API addresses rules only by position, inserts new rules on top and has no call " +
			"that replaces the whole list. The provider therefore re-reads the rules before **every** single write and computes " +
			"the next step from what it just read, so positions that shift — through its own earlier writes or a change made " +
			"elsewhere at the same time — never make it change the wrong rule. A changed rule is edited in place, new rules are " +
			"added on top, superfluous ones deleted. Changes are not atomic: while an apply runs, the server briefly has a mix of " +
			"old and new rules. A rule added at the top costs one write; a rule added further down costs one write per rule " +
			"below the top, because new rules can only be inserted on top and the others are then rewritten in place.\n\n" +
			"Rules created in the panel with settings this resource cannot express (a macro, an interface, logging, an ICMP type) " +
			"are counted in `unsupported_rules` and replaced by the next apply.\n\n" +
			"Whether the firewall is switched on and its default policies are shown in `firewall_enabled`, `policy_in` and " +
			"`policy_out`; the API offers no way to change them (use the customer panel).\n\n" +
			"Import with the server id, e.g. `terraform import prepaidhost_firewall.web 12345`.\n\n" +
			"Needs a token with the scopes `rootserver:firewall:read` and `rootserver:firewall:write`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The server id.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"server_id": schema.Int64Attribute{
				MarkdownDescription: "Id of the cloud server (`prepaidhost_cloud_server.<name>.id`) or root server. Changing it moves the rule set to another server.",
				Required:            true,
				Validators:          []validator.Int64{int64validator.AtLeast(1)},
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"rules": schema.ListNestedAttribute{
				MarkdownDescription: "The customer rules in order; `[]` means none.",
				Required:            true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						MarkdownDescription: "Direction: `in` or `out`.",
						Required:            true,
						Validators:          []validator.String{stringvalidator.OneOf("in", "out")},
					},
					"action": schema.StringAttribute{
						MarkdownDescription: "`ACCEPT`, `DROP` or `REJECT`.",
						Required:            true,
						Validators:          []validator.String{stringvalidator.OneOf("ACCEPT", "DROP", "REJECT")},
					},
					"proto": optStr("Protocol: `tcp`, `udp` or `icmp`; omit for any.", stringvalidator.OneOf("tcp", "udp", "icmp")),
					"dport": optStr("Destination port(s), e.g. `22`, `8000:8100` or `80,443`. Port 25 is managed by the platform and refused.", ports, stringvalidator.LengthAtMost(100)),
					"sport": optStr("Source port(s), same format as `dport`.", ports, stringvalidator.LengthAtMost(100)),
					"source": optStr("Source address, CIDR range or comma-separated list, e.g. `203.0.113.10` or `198.51.100.0/24`; omit for any.",
						addrs, stringvalidator.LengthAtMost(255)),
					"dest":    optStr("Destination address, CIDR range or comma-separated list; omit for any.", addrs, stringvalidator.LengthAtMost(255)),
					"comment": optStr("Comment, max. 255 characters.", stringvalidator.LengthAtMost(255)),
					"enabled": schema.BoolAttribute{
						MarkdownDescription: "Whether the rule is active. Defaults to `true`.",
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(true),
					},
				}},
			},
			"firewall_enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the server's firewall is switched on. Rules have no effect while it is off. Read-only.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"policy_in": schema.StringAttribute{
				MarkdownDescription: "What happens to incoming traffic no rule matched (`ACCEPT`, `DROP` or `REJECT`). Read-only.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"policy_out": schema.StringAttribute{
				MarkdownDescription: "What happens to outgoing traffic no rule matched. Read-only.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"unsupported_rules": schema.Int64Attribute{
				MarkdownDescription: "Number of rules on the server with settings this resource cannot express (macro, interface, " +
					"logging, ICMP type). A value above 0 plans an update that replaces them.",
				Computed: true,
			},
		},
	}
}

func (r *firewallResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = resourceClient(req, &resp.Diagnostics)
}

// ModifyPlan plans unsupported_rules = 0: after an apply none are left, and a
// state with some therefore shows a change even when the rules look equal.
func (r *firewallResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("unsupported_rules"), types.Int64Value(0))...)
}

func firewallPath(serverID int64, suffix string) string {
	return "/rootserver/" + strconv.FormatInt(serverID, 10) + "/firewall" + suffix
}

func (r *firewallResource) read(ctx context.Context, serverID int64) (*firewallState, error) {
	var out firewallAPI
	if err := r.client.DoRaw(ctx, http.MethodGet, firewallPath(serverID, ""), nil, &out); err != nil {
		return nil, err
	}
	data := out.Data
	if data == nil {
		data = out.Result
	}
	if data == nil {
		return nil, fmt.Errorf("the firewall answer of server %d holds no rules", serverID)
	}
	st := &firewallState{options: data.Options}
	for _, raw := range data.Rules {
		rule, err := ruleFromAPI(raw)
		if err != nil {
			return nil, err
		}
		st.rules = append(st.rules, rule)
	}
	return st, nil
}

func ruleFromModel(m firewallRuleModel) fwRule {
	return fwRule{
		Type:    m.Type.ValueString(),
		Action:  m.Action.ValueString(),
		Proto:   m.Proto.ValueString(),
		Dport:   m.Dport.ValueString(),
		Sport:   m.Sport.ValueString(),
		Source:  m.Source.ValueString(),
		Dest:    m.Dest.ValueString(),
		Comment: m.Comment.ValueString(),
		Enabled: m.Enabled.IsNull() || m.Enabled.ValueBool(),
	}
}

func optional(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

func modelFromRule(r fwRule) firewallRuleModel {
	return firewallRuleModel{
		Type:    types.StringValue(r.Type),
		Action:  types.StringValue(r.Action),
		Proto:   optional(r.Proto),
		Dport:   optional(r.Dport),
		Sport:   optional(r.Sport),
		Source:  optional(r.Source),
		Dest:    optional(r.Dest),
		Comment: optional(r.Comment),
		Enabled: types.BoolValue(r.Enabled),
	}
}

// apply converges the server's rules to desired; see nextFirewallStep. It
// returns the final state.
func (r *firewallResource) apply(ctx context.Context, serverID int64, desired []fwRule) (*firewallState, error) {
	ctx = client.AllowThrottleRetry(ctx)
	var (
		last     *fwStep
		lastRule fwRule
		retries  int
		limit    = -1
	)
	for writes := 0; ; writes++ {
		st, err := r.read(ctx, serverID)
		if err != nil {
			return nil, err
		}
		if limit < 0 {
			limit = 4*(len(st.rules)+len(desired)) + 10
		}
		step, done := nextFirewallStep(st.rules, desired)
		if done {
			return st, nil
		}
		if writes >= limit {
			return nil, fmt.Errorf("the firewall of server %d did not reach the configured rules after %d writes; "+
				"is something else changing the rules at the same time?", serverID, writes)
		}
		// The same in-place step twice in a row: the API stores the value differently than it was sent.
		if last != nil && *last == step && (step.Kind == fwUpdate || step.Kind == fwToggle) {
			return nil, fmt.Errorf("rule %d of server %d does not take the configured value: the API kept %q after setting %q",
				step.Current+1, serverID, st.rules[step.Current].describe(), lastRule.describe())
		}

		var werr error
		switch step.Kind {
		case fwCreate:
			werr = r.client.DoRaw(ctx, http.MethodPost, firewallPath(serverID, ""), desired[step.Desired].requestBody(true), nil)
		case fwUpdate:
			werr = r.client.DoRaw(ctx, http.MethodPut, firewallPath(serverID, "/"+strconv.FormatInt(st.rules[step.Current].Pos, 10)),
				desired[step.Desired].requestBody(false), nil)
		case fwToggle:
			werr = r.client.DoRaw(ctx, http.MethodPut, firewallPath(serverID, "/"+strconv.FormatInt(st.rules[step.Current].Pos, 10)+"/toggle"),
				map[string]any{"enabled": desired[step.Desired].Enabled}, nil)
		case fwDelete:
			werr = r.client.DoRaw(ctx, http.MethodDelete, firewallPath(serverID, "/"+strconv.FormatInt(st.rules[step.Current].Pos, 10)), nil, nil)
		}
		if werr != nil {
			// 404 on a position: the rules moved since the read (a change elsewhere). Read again and re-plan.
			if step.Kind != fwCreate && client.IsNotFound(werr) && retries < maxFirewallWriteRetries {
				retries++
				last = nil
				continue
			}
			return nil, fmt.Errorf("%s of rule %d failed: %w", step.Kind, step.Current+1, werr)
		}
		s := step
		last = &s
		if step.Kind != fwDelete {
			lastRule = desired[step.Desired]
		}
	}
}

// fill copies the API state into m. Rules equal to the prior ones (after
// the API's normalization, e.g. "1000-2000" → "1000:2000") keep their
// configured spelling.
func (m *firewallModel) fill(st *firewallState) {
	prior := m.Rules
	m.Rules = make([]firewallRuleModel, 0, len(st.rules))
	unsupported := int64(0)
	for i, rule := range st.rules {
		if len(rule.Unsupported) > 0 {
			unsupported++
		}
		if i < len(prior) && ruleEqual(rule, ruleFromModel(prior[i])) {
			m.Rules = append(m.Rules, prior[i])
			continue
		}
		m.Rules = append(m.Rules, modelFromRule(rule))
	}
	m.UnsupportedRules = types.Int64Value(unsupported)

	m.FirewallEnabled = types.BoolValue(anyString(st.options["enable"]) == "1")
	in, out := anyString(st.options["policy_in"]), anyString(st.options["policy_out"])
	if in == "" {
		in = "DROP" // Proxmox's default for a VM firewall
	}
	if out == "" {
		out = "ACCEPT"
	}
	m.PolicyIn, m.PolicyOut = types.StringValue(in), types.StringValue(out)
	m.ID = types.StringValue(strconv.FormatInt(m.ServerID.ValueInt64(), 10))
}

func warnFirewallOff(diags *diag.Diagnostics, m *firewallModel) {
	if !m.FirewallEnabled.ValueBool() {
		diags.AddWarning("The server's firewall is switched off",
			fmt.Sprintf("The rules of server %d are stored, but have no effect until the firewall is switched on in the customer panel "+
				"(the API cannot switch it on).", m.ServerID.ValueInt64()))
	}
}

func (r *firewallResource) desired(m *firewallModel) []fwRule {
	out := make([]fwRule, 0, len(m.Rules))
	for _, rule := range m.Rules {
		out = append(out, ruleFromModel(rule))
	}
	return out
}

func (r *firewallResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan firewallModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	serverID := plan.ServerID.ValueInt64()

	before, err := r.read(ctx, serverID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the firewall rules", err)
		return
	}
	if n := len(before.rules); n > 0 {
		lines := make([]string, 0, n)
		for i, rule := range before.rules {
			lines = append(lines, fmt.Sprintf("  %d. %s", i+1, rule.describe()))
		}
		resp.Diagnostics.AddWarning("Existing firewall rules replaced",
			fmt.Sprintf("Server %d had %d firewall rule(s) that prepaidhost_firewall now replaces with the configured ones:\n%s",
				serverID, n, strings.Join(lines, "\n")))
	}

	st, err := r.apply(ctx, serverID, r.desired(&plan))
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not set the firewall rules", err)
		return
	}
	plan.fill(st)
	warnFirewallOff(&resp.Diagnostics, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *firewallResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state firewallModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	st, err := r.read(ctx, state.ServerID.ValueInt64())
	if err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIError(&resp.Diagnostics, "Could not read the firewall rules", err)
		return
	}
	state.fill(st)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *firewallResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan firewallModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	st, err := r.apply(ctx, plan.ServerID.ValueInt64(), r.desired(&plan))
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not set the firewall rules", err)
		return
	}
	plan.fill(st)
	warnFirewallOff(&resp.Diagnostics, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete removes all customer rules; the system rules stay.
func (r *firewallResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state firewallModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := r.apply(ctx, state.ServerID.ValueInt64(), nil); err != nil && !client.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Could not delete the firewall rules", err)
	}
}

func (r *firewallResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	serverID, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil || serverID < 1 {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Expected the numeric server id, got %q.", req.ID))
		return
	}
	st, err := r.read(ctx, serverID)
	if err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the firewall rules", err)
		return
	}
	m := firewallModel{ServerID: types.Int64Value(serverID)}
	m.fill(st)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
