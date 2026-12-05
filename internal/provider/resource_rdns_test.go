// Copyright (c) Prepaid-Host
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/prepaid-host/terraform-provider-prepaidhost/internal/testapi"
)

const rdnsAddr = "prepaidhost_rdns.mail"

func rdnsConfig(api *testapi.Server, serverID int64, address, hostname string) string {
	return providerConfig(api) + fmt.Sprintf(`
resource "prepaidhost_rdns" "mail" {
  server_id = %d
  address   = %q
  hostname  = %q
}
`, serverID, address, hostname)
}

// cloudIPv4 is the address the mock gives a cloud server.
func cloudIPv4(id int64) string { return fmt.Sprintf("203.0.113.%d", id%250) }

func TestAccRdns_IPv4Lifecycle(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "mail", "cs1", "")
	ip := cloudIPv4(id)

	accTest(t,
		resource.TestStep{
			Config: rdnsConfig(api, id, ip, "mail.example.com"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(rdnsAddr, "id", fmt.Sprintf("%d/%s", id, ip)),
				resource.TestCheckResourceAttr(rdnsAddr, "family", "ipv4"),
				func(*terraform.State) error {
					if got := api.Rdns(id)[ip]; got != "mail.example.com" {
						return fmt.Errorf("PTR = %q", got)
					}
					return nil
				},
			),
		},
		// New hostname: changed in place.
		resource.TestStep{
			Config: rdnsConfig(api, id, ip, "smtp.example.com"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(rdnsAddr, plancheck.ResourceActionUpdate)},
			},
			Check: func(*terraform.State) error {
				if got := api.Rdns(id)[ip]; got != "smtp.example.com" {
					return fmt.Errorf("PTR = %q", got)
				}
				return nil
			},
		},
		// Changed outside Terraform: set back.
		resource.TestStep{
			PreConfig: func() { api.SetRdns(id, ip, "other.example.net") },
			Config:    rdnsConfig(api, id, ip, "smtp.example.com"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(rdnsAddr, plancheck.ResourceActionUpdate)},
			},
			Check: func(*terraform.State) error {
				if got := api.Rdns(id)[ip]; got != "smtp.example.com" {
					return fmt.Errorf("PTR = %q, want it set back", got)
				}
				return nil
			},
		},
		// Reset to the default outside Terraform: created again.
		resource.TestStep{
			PreConfig: func() { api.SetRdns(id, ip, "") },
			Config:    rdnsConfig(api, id, ip, "smtp.example.com"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(rdnsAddr, plancheck.ResourceActionCreate)},
			},
		},
		resource.TestStep{
			ResourceName:      rdnsAddr,
			ImportState:       true,
			ImportStateVerify: true,
		},
	)

	// destroy resets the address to the platform default.
	if got, ok := api.Rdns(id)[ip]; ok {
		t.Errorf("PTR after destroy = %q, want reset", got)
	}
}

// The API lists IPv6 records without their address (RdnsIPv6WithoutAddress):
// the record stays in the state and is still removed on destroy.
func TestAccRdns_IPv6WithoutAddressInListing(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "mail", "cs1", "")
	api.UpdateResource(testapi.ResourceCloudServer, id, func(a map[string]any) { a["ipv6_prefix"] = "2001:db8:1:2::" })
	api.With(func(st *testapi.State) { st.RdnsIPv6WithoutAddress = true })
	ip := "2001:db8:1:2::25"

	accTest(t,
		resource.TestStep{
			Config: rdnsConfig(api, id, ip, "mail.example.com"),
			Check:  resource.TestCheckResourceAttr(rdnsAddr, "family", "ipv6"),
		},
		// Refresh keeps it (no perpetual re-create).
		resource.TestStep{
			Config: rdnsConfig(api, id, ip, "mail.example.com"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
	)
	if n := len(api.Rdns(id)); n != 0 {
		t.Errorf("%d IPv6 records left after destroy", n)
	}
}

// With addresses in the listing, a removed IPv6 record is noticed and created again.
func TestAccRdns_IPv6DriftDetected(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "mail", "cs1", "")
	api.UpdateResource(testapi.ResourceCloudServer, id, func(a map[string]any) { a["ipv6_prefix"] = "2001:db8:1:2::" })
	ip := "2001:db8:1:2::25"

	accTest(t,
		resource.TestStep{Config: rdnsConfig(api, id, ip, "mail.example.com")},
		resource.TestStep{
			PreConfig: func() { api.SetRdns(id, ip, "changed.example.net") },
			Config:    rdnsConfig(api, id, ip, "mail.example.com"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(rdnsAddr, plancheck.ResourceActionUpdate)},
			},
		},
	)
}

func TestAccRdns_AddressNotOnServer(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "mail", "cs1", "")

	accTest(t, resource.TestStep{
		Config:      rdnsConfig(api, id, "198.51.100.7", "mail.example.com"),
		ExpectError: re(`(?s)Could not set the reverse DNS record.*ADDRESS_NOT_ON_SERVER`),
	})
	if n := api.CallCount(http.MethodPut, "/rootserver/{id}/rdns"); n != 1 {
		t.Errorf("PUT calls = %d, want 1", n)
	}
}

func TestAccRdns_InvalidHostname(t *testing.T) {
	api := testapi.New(t)
	for _, host := range []string{"203.0.113.5", "ip.rdns.prepaid-host.com", "mail.example.com.", "nodot"} {
		accTest(t, resource.TestStep{
			Config:      rdnsConfig(api, 1, "203.0.113.5", host),
			ExpectError: re(`Invalid (host name|Attribute Value Match)`),
		})
	}
	if n := api.WriteCount(); n != 0 {
		t.Errorf("writes = %d, want none", n)
	}
}
