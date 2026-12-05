// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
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

// A bigger type is a resize in place: same id, no new server.
func TestAccCloudServer_TypeChangeResizesInPlace(t *testing.T) {
	api := testapi.New(t)
	var firstID string

	accTest(t,
		resource.TestStep{
			Config: cloudConfig(api, "web-01", "cs1"),
			Check:  resource.TestCheckResourceAttrWith(cloudAddr, "id", func(v string) error { firstID = v; return nil }),
		},
		resource.TestStep{
			Config: cloudConfig(api, "web-01", "cs2"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(cloudAddr, "server_type", "cs2"),
				resource.TestCheckResourceAttr(cloudAddr, "cores", "2"),
				resource.TestCheckResourceAttr(cloudAddr, "disk_gb", "60"),
				resource.TestCheckResourceAttr(cloudAddr, "status", "running"),
				resource.TestCheckResourceAttrWith(cloudAddr, "id", func(v string) error {
					if v != firstID {
						return fmt.Errorf("id changed from %s to %s: the server was replaced", firstID, v)
					}
					return nil
				}),
				func(*terraform.State) error {
					if n := api.CallCount(http.MethodPost, "/cloud/servers/{id}/resize"); n != 1 {
						return fmt.Errorf("resize calls = %d, want 1", n)
					}
					if n := api.CallCount(http.MethodDelete, "/cloud/servers/{id}"); n != 0 {
						return fmt.Errorf("DELETE calls = %d, want 0 (in place)", n)
					}
					for _, r := range api.Requests() {
						if r.Pattern == "/cloud/servers/{id}/resize" && !strings.Contains(string(r.Body), `"server_type":"cs2"`) {
							return fmt.Errorf("resize body = %s", r.Body)
						}
					}
					return nil
				},
			),
		},
	)
}

// A type with a smaller disk cannot be resized to: the server is replaced.
func TestAccCloudServer_SmallerDiskReplaces(t *testing.T) {
	api := testapi.New(t)

	accTest(t,
		resource.TestStep{Config: cloudConfig(api, "web-01", "cm1")},
		resource.TestStep{
			Config: cloudConfig(api, "web-01", "cs1"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(cloudAddr, plancheck.ResourceActionDestroyBeforeCreate)},
			},
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(cloudAddr, "memory_gb", "2"),
				func(*terraform.State) error {
					if n := api.CallCount(http.MethodDelete, "/cloud/servers/{id}"); n != 1 {
						return fmt.Errorf("DELETE calls = %d, want 1 (replace)", n)
					}
					if n := api.CallCount(http.MethodPost, "/cloud/servers/{id}/resize"); n != 0 {
						return fmt.Errorf("resize calls = %d, want 0", n)
					}
					return nil
				},
			),
		},
	)
}

func TestAccCloudServer_ResizeRefused(t *testing.T) {
	api := testapi.New(t)
	api.InjectResponse(http.MethodPost, "/cloud/servers/{id}/resize", 1,
		testapi.Fail(http.StatusConflict, "RESIZE_NOT_POSSIBLE", "A task is running on the server.", nil))

	accTest(t,
		resource.TestStep{Config: cloudConfig(api, "web-01", "cs1")},
		resource.TestStep{
			Config:      cloudConfig(api, "web-01", "cs2"),
			ExpectError: re(`(?s)Could not resize the cloud server.*RESIZE_NOT_POSSIBLE`),
		},
		// The state still has the old type; the next apply resizes.
		resource.TestStep{
			Config: cloudConfig(api, "web-01", "cs2"),
			Check:  resource.TestCheckResourceAttr(cloudAddr, "server_type", "cs2"),
		},
	)
}

// The resize charges a reserve like an order: 402 INSUFFICIENT_BALANCE is reported, the state keeps the old type.
func TestAccCloudServer_ResizeInsufficientBalance(t *testing.T) {
	api := testapi.New(t)
	api.InjectResponse(http.MethodPost, "/cloud/servers/{id}/resize", 1,
		testapi.Fail(http.StatusPaymentRequired, "INSUFFICIENT_BALANCE", "The balance does not cover the reserve.", map[string]any{"missing_amount": 3.5}))

	accTest(t,
		resource.TestStep{Config: cloudConfig(api, "web-01", "cs1")},
		resource.TestStep{
			Config:      cloudConfig(api, "web-01", "cs2"),
			ExpectError: re(`(?s)Could not resize the cloud server.*HTTP 402 INSUFFICIENT_BALANCE`),
		},
		resource.TestStep{
			Config:   cloudConfig(api, "web-01", "cs1"),
			PlanOnly: true,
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
