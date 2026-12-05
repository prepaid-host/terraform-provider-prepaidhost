// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/client"
)

var (
	_ datasource.DataSourceWithConfigure = &cloudServerTypesDataSource{}
	_ datasource.DataSourceWithConfigure = &cloudLocationsDataSource{}
	_ datasource.DataSourceWithConfigure = &cloudImagesDataSource{}
)

// dataSourceClient is the Configure of every data source: it takes the
// shared API client from the provider.
func dataSourceClient(req datasource.ConfigureRequest, diags *diag.Diagnostics) *client.Client {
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

// regexValidator checks that a string is a valid Go (RE2) regular expression.
type regexValidator struct{}

func (regexValidator) Description(context.Context) string {
	return "must be a valid regular expression (RE2 syntax)"
}
func (v regexValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (regexValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := regexp.Compile(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid regular expression", err.Error())
	}
}

// ---- prepaidhost_cloud_server_types ----

// NewCloudServerTypesDataSource returns the prepaidhost_cloud_server_types data source.
func NewCloudServerTypesDataSource() datasource.DataSource { return &cloudServerTypesDataSource{} }

type cloudServerTypesDataSource struct{ client *client.Client }

type cloudServerTypesModel struct {
	Family             types.String      `tfsdk:"family"`
	CapHours           types.Int64       `tfsdk:"cap_hours"`
	BillingUnitSeconds types.Int64       `tfsdk:"billing_unit_seconds"`
	ServerTypes        []cloudServerType `tfsdk:"server_types"`
}

// cloudServerType is one entry of GET /cloud/server-types.
type cloudServerType struct {
	ID           string  `tfsdk:"id" json:"id"`
	Name         string  `tfsdk:"name" json:"name"`
	Family       string  `tfsdk:"family" json:"family"`
	Cores        int64   `tfsdk:"cores" json:"cores"`
	MemoryGB     int64   `tfsdk:"memory_gb" json:"memory_gb"`
	DiskGB       int64   `tfsdk:"disk_gb" json:"disk_gb"`
	PriceMonthly float64 `tfsdk:"price_monthly" json:"price_monthly"`
	PriceHourly  float64 `tfsdk:"price_hourly" json:"price_hourly"`
}

func (d *cloudServerTypesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_server_types"
}

func (d *cloudServerTypesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The cloud server types (`GET /cloud/server-types`) with their gross prices in EUR. " +
			"A cloud server is billed per started hour; the hourly price is the monthly price divided by `cap_hours`, " +
			"and a server never costs more than its monthly price in a calendar month.\n\n" +
			"Works with any valid token; no scope is needed.",
		Attributes: map[string]schema.Attribute{
			"family": schema.StringAttribute{
				MarkdownDescription: "Only list types of this family: `s` (shared vCPU, 2 GB RAM per core) or `m` (shared vCPU, 4 GB RAM per core).",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"cap_hours": schema.Int64Attribute{
				MarkdownDescription: "Hours after which a server has cost its monthly price; the rest of the calendar month is free.",
				Computed:            true,
			},
			"billing_unit_seconds": schema.Int64Attribute{
				MarkdownDescription: "Billing unit in seconds (`3600`): every started unit is billed in full.",
				Computed:            true,
			},
			"server_types": schema.ListNestedAttribute{
				MarkdownDescription: "The server types, in the order of the API.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":            schema.StringAttribute{MarkdownDescription: "Type id for `server_type` of `prepaidhost_cloud_server`, e.g. `cs2`.", Computed: true},
					"name":          schema.StringAttribute{MarkdownDescription: "Display name, e.g. `CS2`.", Computed: true},
					"family":        schema.StringAttribute{MarkdownDescription: "`s` or `m`.", Computed: true},
					"cores":         schema.Int64Attribute{MarkdownDescription: "vCPUs.", Computed: true},
					"memory_gb":     schema.Int64Attribute{MarkdownDescription: "RAM in GB.", Computed: true},
					"disk_gb":       schema.Int64Attribute{MarkdownDescription: "NVMe disk in GB.", Computed: true},
					"price_monthly": schema.Float64Attribute{MarkdownDescription: "Gross monthly price in EUR (the monthly cap).", Computed: true},
					"price_hourly":  schema.Float64Attribute{MarkdownDescription: "Gross price per started hour in EUR.", Computed: true},
				}},
			},
		},
	}
}

func (d *cloudServerTypesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = dataSourceClient(req, &resp.Diagnostics)
}

func (d *cloudServerTypesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg cloudServerTypesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// DoRaw: the answer carries cap_hours and billing_unit_seconds in "meta".
	var out struct {
		Result []cloudServerType `json:"result"`
		Meta   struct {
			CapHours           int64 `json:"cap_hours"`
			BillingUnitSeconds int64 `json:"billing_unit_seconds"`
		} `json:"meta"`
	}
	if err := d.client.DoRaw(ctx, http.MethodGet, "/cloud/server-types", nil, &out); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the cloud server types", err)
		return
	}

	cfg.ServerTypes = []cloudServerType{}
	for _, t := range out.Result {
		if !cfg.Family.IsNull() && t.Family != cfg.Family.ValueString() {
			continue
		}
		cfg.ServerTypes = append(cfg.ServerTypes, t)
	}
	cfg.CapHours = types.Int64Value(out.Meta.CapHours)
	cfg.BillingUnitSeconds = types.Int64Value(out.Meta.BillingUnitSeconds)
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}

// ---- prepaidhost_cloud_locations ----

// NewCloudLocationsDataSource returns the prepaidhost_cloud_locations data source.
func NewCloudLocationsDataSource() datasource.DataSource { return &cloudLocationsDataSource{} }

type cloudLocationsDataSource struct{ client *client.Client }

type cloudLocationsModel struct {
	Locations []cloudLocation `tfsdk:"locations"`
}

// cloudLocation is one entry of GET /cloud/locations.
type cloudLocation struct {
	ID         string `tfsdk:"id" json:"id"`
	City       string `tfsdk:"city" json:"city"`
	Country    string `tfsdk:"country" json:"country"`
	Datacenter string `tfsdk:"datacenter" json:"datacenter"`
}

func (d *cloudLocationsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_locations"
}

func (d *cloudLocationsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The locations cloud servers can be created in (`GET /cloud/locations`). " +
			"Works with any valid token; no scope is needed.",
		Attributes: map[string]schema.Attribute{
			"locations": schema.ListNestedAttribute{
				MarkdownDescription: "The locations.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":         schema.StringAttribute{MarkdownDescription: "Location id for `location` of `prepaidhost_cloud_server`, e.g. `fra1`.", Computed: true},
					"city":       schema.StringAttribute{MarkdownDescription: "City.", Computed: true},
					"country":    schema.StringAttribute{MarkdownDescription: "ISO 3166-1 country code, e.g. `DE`.", Computed: true},
					"datacenter": schema.StringAttribute{MarkdownDescription: "Data center.", Computed: true},
				}},
			},
		},
	}
}

func (d *cloudLocationsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = dataSourceClient(req, &resp.Diagnostics)
}

func (d *cloudLocationsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	out := cloudLocationsModel{Locations: []cloudLocation{}}
	if err := d.client.Do(ctx, http.MethodGet, "/cloud/locations", nil, &out.Locations, nil); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the cloud locations", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// ---- prepaidhost_cloud_images ----

// NewCloudImagesDataSource returns the prepaidhost_cloud_images data source.
func NewCloudImagesDataSource() datasource.DataSource { return &cloudImagesDataSource{} }

type cloudImagesDataSource struct{ client *client.Client }

type cloudImagesModel struct {
	Name      types.String `tfsdk:"name"`
	NameRegex types.String `tfsdk:"name_regex"`
	OSFamily  types.String `tfsdk:"os_family"`
	IDs       []int64      `tfsdk:"ids"`
	Images    []cloudImage `tfsdk:"images"`
}

// cloudImage is one entry of GET /cloud/images.
type cloudImage struct {
	ID       int64  `tfsdk:"id" json:"id"`
	Name     string `tfsdk:"name" json:"name"`
	OSFamily string `tfsdk:"os_family" json:"os_family"`
}

func (d *cloudImagesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_images"
}

func (d *cloudImagesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The operating system images for cloud servers (`GET /cloud/images`), optionally filtered. " +
			"The filters combine (all must match). An empty result is not an error; check `length(...ids)` in a " +
			"`precondition` if the configuration needs exactly one image.\n\n" +
			"Works with any valid token; no scope is needed.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "Only the image with exactly this name, e.g. `Debian 12`.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"name_regex": schema.StringAttribute{
				MarkdownDescription: "Only images whose name matches this regular expression (RE2 syntax), e.g. `^Debian`.",
				Optional:            true,
				Validators:          []validator.String{regexValidator{}},
			},
			"os_family": schema.StringAttribute{
				MarkdownDescription: "Only images of this operating system family, e.g. `linux`.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"ids": schema.ListAttribute{
				MarkdownDescription: "Ids of the matching images, in the order of the API (ascending id).",
				Computed:            true,
				ElementType:         types.Int64Type,
			},
			"images": schema.ListNestedAttribute{
				MarkdownDescription: "The matching images.",
				Computed:            true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":        schema.Int64Attribute{MarkdownDescription: "Image id for `image_id` of `prepaidhost_cloud_server`.", Computed: true},
					"name":      schema.StringAttribute{MarkdownDescription: "Operating system name.", Computed: true},
					"os_family": schema.StringAttribute{MarkdownDescription: "Operating system family, e.g. `linux`.", Computed: true},
				}},
			},
		},
	}
}

func (d *cloudImagesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = dataSourceClient(req, &resp.Diagnostics)
}

func (d *cloudImagesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg cloudImagesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var nameRe *regexp.Regexp
	if !cfg.NameRegex.IsNull() {
		var err error
		if nameRe, err = regexp.Compile(cfg.NameRegex.ValueString()); err != nil {
			resp.Diagnostics.AddError("Invalid name_regex", err.Error())
			return
		}
	}

	var all []cloudImage
	if err := d.client.Do(ctx, http.MethodGet, "/cloud/images", nil, &all, nil); err != nil {
		addAPIError(&resp.Diagnostics, "Could not read the cloud images", err)
		return
	}

	cfg.Images, cfg.IDs = []cloudImage{}, []int64{}
	for _, img := range all {
		if !cfg.Name.IsNull() && img.Name != cfg.Name.ValueString() {
			continue
		}
		if !cfg.OSFamily.IsNull() && img.OSFamily != cfg.OSFamily.ValueString() {
			continue
		}
		if nameRe != nil && !nameRe.MatchString(img.Name) {
			continue
		}
		cfg.Images = append(cfg.Images, img)
		cfg.IDs = append(cfg.IDs, img.ID)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
