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

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

var (
	_ datasource.DataSourceWithConfigure        = &cloudServerDataSource{}
	_ datasource.DataSourceWithConfigValidators = &cloudServerDataSource{}
	_ datasource.DataSourceWithConfigure        = &cloudServersDataSource{}
	_ datasource.DataSourceWithConfigure        = &cloudUsageDataSource{}
)

// numericID is a server id as a string attribute.
var numericID = regexp.MustCompile(`^[0-9]+$`)

// cloudServerData is one cloud server as GET /cloud/servers[/{id}] returns
// it (CloudServerPresenter) — json tags for the API, tfsdk tags for the
// entries of prepaidhost_cloud_servers.
type cloudServerData struct {
	ID               int64        `tfsdk:"id" json:"id"`
	Name             *string      `tfsdk:"name" json:"name"`
	Status           string       `tfsdk:"status" json:"status"`
	ServerType       string       `tfsdk:"server_type" json:"server_type"`
	Location         string       `tfsdk:"location" json:"location"`
	ImageID          *int64       `tfsdk:"image_id" json:"image_id"`
	Cores            int64        `tfsdk:"cores" json:"cores"`
	MemoryGB         int64        `tfsdk:"memory_gb" json:"memory_gb"`
	DiskGB           int64        `tfsdk:"disk_gb" json:"disk_gb"`
	IPv4             []string     `tfsdk:"ipv4" json:"ipv4"`
	ClientReference  *string      `tfsdk:"client_reference" json:"client_reference"`
	CreatedAt        *string      `tfsdk:"created_at" json:"created_at"`
	BillingStartedAt *string      `tfsdk:"billing_started_at" json:"billing_started_at"`
	Billing          cloudBilling `tfsdk:"billing" json:"billing"`
}

// cloudBilling is the "billing" object of a cloud server.
type cloudBilling struct {
	PriceHourly     float64 `tfsdk:"price_hourly" json:"price_hourly"`
	PriceMonthlyCap float64 `tfsdk:"price_monthly_cap" json:"price_monthly_cap"`
	Month           string  `tfsdk:"month" json:"month"`
	MonthToDate     float64 `tfsdk:"month_to_date" json:"month_to_date"`
	Capped          bool    `tfsdk:"capped" json:"capped"`
	PaidUntil       *string `tfsdk:"paid_until" json:"paid_until"`
	Currency        string  `tfsdk:"currency" json:"currency"`
}

func (s *cloudServerData) normalize() {
	if s.IPv4 == nil {
		s.IPv4 = []string{}
	}
}

// cloudServerAttributes are the computed attributes of a cloud server,
// shared by both data sources. id and name are added by the caller.
func cloudServerAttributes() map[string]schema.Attribute {
	str := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{MarkdownDescription: desc, Computed: true}
	}
	num := func(desc string) schema.Int64Attribute {
		return schema.Int64Attribute{MarkdownDescription: desc, Computed: true}
	}
	money := func(desc string) schema.Float64Attribute {
		return schema.Float64Attribute{MarkdownDescription: desc, Computed: true}
	}
	return map[string]schema.Attribute{
		"status":      str("`provisioning`, `running`, `stopped` (still billed) or `suspended` (stopped because the balance ran out)."),
		"server_type": str("Server type, e.g. `cs2`."),
		"location":    str("Location, e.g. `fra1`."),
		"image_id":    num("Image (template) id the server was installed with; null if unknown."),
		"cores":       num("vCPUs."),
		"memory_gb":   num("RAM in GB."),
		"disk_gb":     num("NVMe disk in GB."),
		"ipv4": schema.ListAttribute{
			MarkdownDescription: "Public IPv4 addresses.",
			Computed:            true,
			ElementType:         types.StringType,
		},
		"client_reference":   str("Client reference the server was created with (the `Idempotency-Key` of `prepaidhost_cloud_server`); null if none."),
		"created_at":         str("When the server was ordered (RFC 3339)."),
		"billing_started_at": str("When billing started — once the installation was done (RFC 3339); null while provisioning."),
		"billing": schema.SingleNestedAttribute{
			MarkdownDescription: "Costs of the current calendar month, gross in `currency`.",
			Computed:            true,
			Attributes: map[string]schema.Attribute{
				"price_hourly":      money("Price per started hour."),
				"price_monthly_cap": money("The most this server costs in a calendar month."),
				"month":             str("The calendar month the figures refer to (`YYYY-MM`)."),
				"month_to_date":     money("Charged in this month so far."),
				"capped":            schema.BoolAttribute{MarkdownDescription: "Whether the monthly cap is reached; the rest of the month is free.", Computed: true},
				"paid_until":        str("End of the prepaid hour (RFC 3339)."),
				"currency":          str("`EUR`."),
			},
		},
	}
}

// ---- prepaidhost_cloud_server ----

// NewCloudServerDataSource returns the prepaidhost_cloud_server data source.
func NewCloudServerDataSource() datasource.DataSource { return &cloudServerDataSource{} }

type cloudServerDataSource struct{ client *client.Client }

type cloudServerDataModel struct {
	ID               types.String  `tfsdk:"id"`
	Name             types.String  `tfsdk:"name"`
	Status           types.String  `tfsdk:"status"`
	ServerType       types.String  `tfsdk:"server_type"`
	Location         types.String  `tfsdk:"location"`
	ImageID          types.Int64   `tfsdk:"image_id"`
	Cores            types.Int64   `tfsdk:"cores"`
	MemoryGB         types.Int64   `tfsdk:"memory_gb"`
	DiskGB           types.Int64   `tfsdk:"disk_gb"`
	IPv4             []string      `tfsdk:"ipv4"`
	ClientReference  types.String  `tfsdk:"client_reference"`
	CreatedAt        types.String  `tfsdk:"created_at"`
	BillingStartedAt types.String  `tfsdk:"billing_started_at"`
	Billing          *cloudBilling `tfsdk:"billing"`
}

func (d *cloudServerDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_server"
}

func (d *cloudServerDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := cloudServerAttributes()
	attrs["id"] = schema.StringAttribute{
		MarkdownDescription: "Server id. Exactly one of `id` and `name` must be set.",
		Optional:            true,
		Computed:            true,
		Validators:          []validator.String{stringvalidator.RegexMatches(numericID, "must be a numeric server id")},
	}
	attrs["name"] = schema.StringAttribute{
		MarkdownDescription: "Server name. Exactly one of `id` and `name` must be set; with `name`, exactly one server of the account must carry it.",
		Optional:            true,
		Computed:            true,
		Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "One cloud server of the account with its current costs (`GET /cloud/servers/{id}`), looked up by id or name. " +
			"Deleted servers are not found.\n\n" +
			"Needs a token with the `cloud:read` scope.",
		Attributes: attrs,
	}
}

func (d *cloudServerDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *cloudServerDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = dataSourceClient(req, &resp.Diagnostics)
}

func (d *cloudServerDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg cloudServerDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var server cloudServerData
	if !cfg.ID.IsNull() {
		if err := d.client.Do(ctx, http.MethodGet, "/cloud/servers/"+cfg.ID.ValueString(), nil, &server, nil); err != nil {
			addAPIError(&resp.Diagnostics, "Could not read the cloud server", err)
			return
		}
	} else {
		var all []cloudServerData
		if err := d.client.Do(ctx, http.MethodGet, "/cloud/servers", nil, &all, nil); err != nil {
			addAPIError(&resp.Diagnostics, "Could not list the cloud servers", err)
			return
		}
		name := cfg.Name.ValueString()
		var found []cloudServerData
		for _, s := range all {
			if s.Name != nil && *s.Name == name {
				found = append(found, s)
			}
		}
		switch len(found) {
		case 0:
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Cloud server not found",
				fmt.Sprintf("The account has no cloud server named %q.", name))
			return
		case 1:
			server = found[0]
		default:
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Cloud server name is ambiguous",
				fmt.Sprintf("%d cloud servers are named %q; look the server up by id instead.", len(found), name))
			return
		}
	}

	server.normalize()
	billing := server.Billing
	resp.Diagnostics.Append(resp.State.Set(ctx, &cloudServerDataModel{
		ID:               types.StringValue(strconv.FormatInt(server.ID, 10)),
		Name:             types.StringPointerValue(server.Name),
		Status:           types.StringValue(server.Status),
		ServerType:       types.StringValue(server.ServerType),
		Location:         types.StringValue(server.Location),
		ImageID:          types.Int64PointerValue(server.ImageID),
		Cores:            types.Int64Value(server.Cores),
		MemoryGB:         types.Int64Value(server.MemoryGB),
		DiskGB:           types.Int64Value(server.DiskGB),
		IPv4:             server.IPv4,
		ClientReference:  types.StringPointerValue(server.ClientReference),
		CreatedAt:        types.StringPointerValue(server.CreatedAt),
		BillingStartedAt: types.StringPointerValue(server.BillingStartedAt),
		Billing:          &billing,
	})...)
}

// ---- prepaidhost_cloud_servers ----

// NewCloudServersDataSource returns the prepaidhost_cloud_servers data source.
func NewCloudServersDataSource() datasource.DataSource { return &cloudServersDataSource{} }

type cloudServersDataSource struct{ client *client.Client }

type cloudServersModel struct {
	ClientReference types.String      `tfsdk:"client_reference"`
	IDs             []int64           `tfsdk:"ids"`
	Servers         []cloudServerData `tfsdk:"servers"`
}

func (d *cloudServersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_servers"
}

func (d *cloudServersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := cloudServerAttributes()
	attrs["id"] = schema.Int64Attribute{MarkdownDescription: "Server id (the same id the root server endpoints use).", Computed: true}
	attrs["name"] = schema.StringAttribute{MarkdownDescription: "Server name; null if none was set.", Computed: true}
	resp.Schema = schema.Schema{
		MarkdownDescription: "All cloud servers of the account that are not deleted (`GET /cloud/servers`), ordered by creation. " +
			"Root servers and vServers with a term are not listed.\n\n" +
			"Needs a token with the `cloud:read` scope.",
		Attributes: map[string]schema.Attribute{
			"client_reference": schema.StringAttribute{
				MarkdownDescription: "Only the server created with this client reference.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"ids": schema.ListAttribute{
				MarkdownDescription: "Ids of the listed servers.",
				Computed:            true,
				ElementType:         types.Int64Type,
			},
			"servers": schema.ListNestedAttribute{
				MarkdownDescription: "The servers.",
				Computed:            true,
				NestedObject:        schema.NestedAttributeObject{Attributes: attrs},
			},
		},
	}
}

func (d *cloudServersDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = dataSourceClient(req, &resp.Diagnostics)
}

func (d *cloudServersDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg cloudServersModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	p := "/cloud/servers"
	if !cfg.ClientReference.IsNull() {
		p += "?client_reference=" + url.QueryEscape(cfg.ClientReference.ValueString())
	}
	var all []cloudServerData
	if err := d.client.Do(ctx, http.MethodGet, p, nil, &all, nil); err != nil {
		addAPIError(&resp.Diagnostics, "Could not list the cloud servers", err)
		return
	}

	cfg.Servers, cfg.IDs = make([]cloudServerData, 0, len(all)), make([]int64, 0, len(all))
	for _, s := range all {
		s.normalize()
		cfg.Servers = append(cfg.Servers, s)
		cfg.IDs = append(cfg.IDs, s.ID)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}

// ---- prepaidhost_cloud_usage ----

// NewCloudUsageDataSource returns the prepaidhost_cloud_usage data source.
func NewCloudUsageDataSource() datasource.DataSource { return &cloudUsageDataSource{} }

type cloudUsageDataSource struct{ client *client.Client }

// cloudUsage is GET /cloud/usage — both the API answer and the state.
type cloudUsage struct {
	Balance      float64     `tfsdk:"balance" json:"balance"`
	HourlyBurn   float64     `tfsdk:"hourly_burn" json:"hourly_burn"`
	RuntimeHours *int64      `tfsdk:"runtime_hours" json:"runtime_hours"`
	Servers      int64       `tfsdk:"servers" json:"servers"`
	Limits       cloudLimits `tfsdk:"limits" json:"limits"`
	Currency     string      `tfsdk:"currency" json:"currency"`
}

type cloudLimits struct {
	Servers  int64 `tfsdk:"servers" json:"servers"`
	Cores    int64 `tfsdk:"cores" json:"cores"`
	MemoryGB int64 `tfsdk:"memory_gb" json:"memory_gb"`
}

func (d *cloudUsageDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_usage"
}

func (d *cloudUsageDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Balance, the running costs of all cloud servers and how long the balance lasts (`GET /cloud/usage`). " +
			"Useful for a `check` that warns before the balance runs out — a cloud server is stopped when it does.\n\n" +
			"Needs a token with the `cloud:read` scope.",
		Attributes: map[string]schema.Attribute{
			"balance":       schema.Float64Attribute{MarkdownDescription: "Prepaid balance in `currency`.", Computed: true},
			"hourly_burn":   schema.Float64Attribute{MarkdownDescription: "Cost per hour of all cloud servers together.", Computed: true},
			"runtime_hours": schema.Int64Attribute{MarkdownDescription: "Whole hours the balance lasts at `hourly_burn`; null without cloud servers.", Computed: true},
			"servers":       schema.Int64Attribute{MarkdownDescription: "Number of cloud servers.", Computed: true},
			"limits": schema.SingleNestedAttribute{
				MarkdownDescription: "Limits of the account for cloud servers together (they rise once the account counts as trusted).",
				Computed:            true,
				Attributes: map[string]schema.Attribute{
					"servers":   schema.Int64Attribute{MarkdownDescription: "Maximum number of cloud servers.", Computed: true},
					"cores":     schema.Int64Attribute{MarkdownDescription: "Maximum vCPUs.", Computed: true},
					"memory_gb": schema.Int64Attribute{MarkdownDescription: "Maximum RAM in GB.", Computed: true},
				},
			},
			"currency": schema.StringAttribute{MarkdownDescription: "`EUR`.", Computed: true},
		},
	}
}

func (d *cloudUsageDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = dataSourceClient(req, &resp.Diagnostics)
}

func (d *cloudUsageDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	var out cloudUsage
	if err := d.client.Do(ctx, http.MethodGet, "/cloud/usage", nil, &out, nil); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the cloud usage", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}
