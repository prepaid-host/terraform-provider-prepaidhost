// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/testapi"
)

func TestAccCloudCatalogDataSources(t *testing.T) {
	api := testapi.New(t)

	accTest(t, resource.TestStep{
		Config: providerConfig(api) + `
data "prepaidhost_cloud_server_types" "all" {}
data "prepaidhost_cloud_server_types" "m" {
  family = "m"
}
data "prepaidhost_cloud_locations" "all" {}
data "prepaidhost_cloud_images" "all" {}
data "prepaidhost_cloud_images" "debian" {
  name_regex = "^Debian"
  os_family  = "linux"
}
data "prepaidhost_cloud_images" "exact" {
  name = "Ubuntu 24.04"
}
`,
		Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.all", "server_types.#", "3"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.all", "cap_hours", "672"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.all", "billing_unit_seconds", "3600"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.all", "server_types.1.id", "cs1"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.all", "server_types.1.price_hourly", "0.0059"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.m", "server_types.#", "1"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_server_types.m", "server_types.0.id", "cm1"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_locations.all", "locations.0.id", "fra1"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_locations.all", "locations.0.country", "DE"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_images.all", "images.#", "4"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_images.debian", "ids.#", "2"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_images.debian", "ids.0", "72"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_images.exact", "ids.#", "1"),
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_images.exact", "images.0.id", "80"),
		),
	})
}

func TestAccCloudImagesDataSource_InvalidRegex(t *testing.T) {
	api := testapi.New(t)
	accTest(t, resource.TestStep{
		Config:      providerConfig(api) + `data "prepaidhost_cloud_images" "x" { name_regex = "(" }`,
		ExpectError: re(`Invalid regular expression`),
	})
}

func seedCloudServer(api *testapi.Server, name, serverType, ref string) int64 {
	return api.SeedResource(testapi.ResourceCloudServer, map[string]any{
		"name":             name,
		"server_type":      serverType,
		"location":         "fra1",
		"image_id":         int64(72),
		"client_reference": ref,
		"created_at":       "2026-12-05T10:00:00+00:00",
	})
}

func TestAccCloudServerDataSources(t *testing.T) {
	api := testapi.New(t)
	api.SetBalance(10)
	web := seedCloudServer(api, "web-01", "cs2", "ref-web")
	seedCloudServer(api, "db-01", "cm1", "ref-db")
	seedCloudServer(api, "dup", "cs1", "")
	seedCloudServer(api, "dup", "cs1", "")

	accTest(t,
		resource.TestStep{
			Config: providerConfig(api) + fmt.Sprintf(`
data "prepaidhost_cloud_server" "by_id" {
  id = "%d"
}
data "prepaidhost_cloud_server" "by_name" {
  name = "db-01"
}
data "prepaidhost_cloud_servers" "all" {}
data "prepaidhost_cloud_servers" "ref" {
  client_reference = "ref-web"
}
data "prepaidhost_cloud_usage" "this" {}
`, web),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_id", "name", "web-01"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_id", "status", "running"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_id", "image_id", "72"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_id", "ipv4.#", "1"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_id", "billing.price_monthly_cap", "5.79"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_id", "billing.currency", "EUR"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_name", "server_type", "cm1"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_server.by_name", "memory_gb", "8"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_servers.all", "servers.#", "4"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_servers.ref", "ids.#", "1"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_servers.ref", "ids.0", fmt.Sprint(web)),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_servers.ref", "servers.0.client_reference", "ref-web"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_usage.this", "servers", "4"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_usage.this", "balance", "10"),
				resource.TestCheckResourceAttr("data.prepaidhost_cloud_usage.this", "limits.servers", "2"),
				resource.TestCheckResourceAttrSet("data.prepaidhost_cloud_usage.this", "runtime_hours"),
			),
		},
		resource.TestStep{
			Config:      providerConfig(api) + `data "prepaidhost_cloud_server" "x" { name = "dup" }`,
			ExpectError: re(`ambiguous`),
		},
		resource.TestStep{
			Config:      providerConfig(api) + `data "prepaidhost_cloud_server" "x" { name = "nope" }`,
			ExpectError: re(`no cloud server named`),
		},
		resource.TestStep{
			Config:      providerConfig(api) + `data "prepaidhost_cloud_server" "x" {}`,
			ExpectError: re(`(?i)exactly one`),
		},
		// A valid last step: the post-test destroy runs with the last configuration.
		resource.TestStep{Config: providerConfig(api) + `data "prepaidhost_cloud_server" "x" { name = "db-01" }`},
	)
}

// Without cloud servers the API answers runtime_hours: null.
func TestAccCloudUsageDataSource_NoServers(t *testing.T) {
	api := testapi.New(t)
	accTest(t, resource.TestStep{
		Config: providerConfig(api) + `data "prepaidhost_cloud_usage" "this" {}`,
		Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("data.prepaidhost_cloud_usage.this", "servers", "0"),
			resource.TestCheckNoResourceAttr("data.prepaidhost_cloud_usage.this", "runtime_hours"),
		),
	})
}
