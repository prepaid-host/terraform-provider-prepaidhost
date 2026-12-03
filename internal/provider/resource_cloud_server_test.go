// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/testapi"
)

const cloudAddr = "prepaidhost_cloud_server.web"

func cloudConfig(api *testapi.Server, name, serverType string) string {
	return providerConfig(api) + fmt.Sprintf(`
resource "prepaidhost_cloud_server" "web" {
  name        = %q
  server_type = %q
  image_id    = 72
}
`, name, serverType)
}

func TestAccCloudServer_CreateRenameImportDelete(t *testing.T) {
	api := testapi.New(t)

	accTest(t,
		resource.TestStep{
			Config: cloudConfig(api, "web-01", "cs2"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrSet(cloudAddr, "id"),
				// Create waits until the install is done (the mock answers "provisioning" once).
				resource.TestCheckResourceAttr(cloudAddr, "status", "running"),
				resource.TestCheckResourceAttr(cloudAddr, "location", "fra1"),
				resource.TestCheckResourceAttr(cloudAddr, "cores", "2"),
				resource.TestCheckResourceAttr(cloudAddr, "price_monthly_cap", "5.79"),
				resource.TestCheckResourceAttr(cloudAddr, "price_hourly", "0.0086"),
				resource.TestCheckResourceAttr(cloudAddr, "ipv4.#", "1"),
				func(*terraform.State) error {
					var posts []testapi.RecordedRequest
					for _, r := range api.Requests() {
						if r.Method == http.MethodPost && r.Path == "/cloud/servers" {
							posts = append(posts, r)
						}
					}
					if len(posts) != 1 {
						return fmt.Errorf("POST /cloud/servers calls = %d, want 1", len(posts))
					}
					if key := posts[0].Header.Get("Idempotency-Key"); !strings.HasPrefix(key, "tf-") {
						return fmt.Errorf("Idempotency-Key = %q, want a tf- key", key)
					}
					return nil
				},
			),
		},
		// A new name is a rename in place, not a new server.
		resource.TestStep{
			Config: cloudConfig(api, "web-02", "cs2"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(cloudAddr, "name", "web-02"),
				func(*terraform.State) error {
					if n := api.CallCount(http.MethodPost, "/cloud/servers"); n != 1 {
						return fmt.Errorf("rename created a new server (POST calls = %d)", n)
					}
					if n := api.CallCount(http.MethodPatch, "/cloud/servers/{id}"); n != 1 {
						return fmt.Errorf("PATCH calls = %d, want 1", n)
					}
					return nil
				},
			),
		},
		resource.TestStep{
			ResourceName:      cloudAddr,
			ImportState:       true,
			ImportStateVerify: true,
		},
	)

	// destroy really deletes (unlike prepaidhost_vserver, which only stops auto-renewal).
	if n := len(api.ResourceIDs(testapi.ResourceCloudServer)); n != 0 {
		t.Errorf("%d cloud servers left after destroy", n)
	}
	if got := api.CallCount(http.MethodDelete, "/cloud/servers/{id}"); got != 1 {
		t.Errorf("DELETE calls = %d, want 1", got)
	}
}

func TestAccCloudServer_TypeChangeReplaces(t *testing.T) {
	api := testapi.New(t)

	accTest(t,
		resource.TestStep{Config: cloudConfig(api, "web-01", "cs1")},
		resource.TestStep{
			Config: cloudConfig(api, "web-01", "cm1"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(cloudAddr, "memory_gb", "8"),
				func(*terraform.State) error {
					if n := api.CallCount(http.MethodDelete, "/cloud/servers/{id}"); n != 1 {
						return fmt.Errorf("DELETE calls = %d, want 1 (replace)", n)
					}
					return nil
				},
			),
		},
	)
}

func TestAccCloudServer_UnknownTypeFails(t *testing.T) {
	api := testapi.New(t)

	accTest(t, resource.TestStep{
		Config:      cloudConfig(api, "web-01", "nope"),
		ExpectError: re(`(?s)Could not create the cloud server`),
	})
}
