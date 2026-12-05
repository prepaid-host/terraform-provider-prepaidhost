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

const fwAddr = "prepaidhost_firewall.web"

func firewallConfig(api *testapi.Server, serverID int64, rules string) string {
	return providerConfig(api) + fmt.Sprintf(`
resource "prepaidhost_firewall" "web" {
  server_id = %d
  rules = [%s]
}
`, serverID, rules)
}

const (
	ruleSSH   = `{ type = "in", action = "ACCEPT", proto = "tcp", dport = "22", source = "203.0.113.10", comment = "home" }`
	ruleWeb   = `{ type = "in", action = "ACCEPT", proto = "tcp", dport = "80,443" }`
	ruleRange = `{ type = "in", action = "ACCEPT", proto = "udp", dport = "1000-2000", enabled = false }`
	ruleDrop  = `{ type = "in", action = "DROP" }`
)

// fwSummary renders the server's rules (system rules included) as "type action dport[ off]" for assertions.
func fwSummary(api *testapi.Server, id int64) string {
	var parts []string
	for _, r := range api.Firewall(id) {
		s := fmt.Sprintf("%v %v", r["type"], r["action"])
		if d, ok := r["dport"]; ok {
			s += fmt.Sprintf(" %v", d)
		}
		if src, _ := r["source"].(string); strings.HasPrefix(src, "+") {
			s = "SYS " + s
		}
		if e, _ := r["enable"].(int); e == 0 {
			s += " off"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " | ")
}

func expectFirewall(api *testapi.Server, id int64, want string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := fwSummary(api, id); got != want {
			return fmt.Errorf("firewall =\n  %s\nwant\n  %s", got, want)
		}
		return nil
	}
}

const sys = "SYS in DROP | SYS out DROP 25"

func TestAccFirewall_Lifecycle(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")

	accTest(t,
		resource.TestStep{
			Config: firewallConfig(api, id, strings.Join([]string{ruleSSH, ruleWeb, ruleRange}, ",\n")),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(fwAddr, "id", fmt.Sprint(id)),
				resource.TestCheckResourceAttr(fwAddr, "rules.#", "3"),
				// The configured spelling stays although Proxmox stores 1000:2000.
				resource.TestCheckResourceAttr(fwAddr, "rules.2.dport", "1000-2000"),
				resource.TestCheckResourceAttr(fwAddr, "rules.2.enabled", "false"),
				resource.TestCheckResourceAttr(fwAddr, "rules.0.enabled", "true"),
				resource.TestCheckResourceAttr(fwAddr, "firewall_enabled", "true"),
				resource.TestCheckResourceAttr(fwAddr, "policy_in", "DROP"),
				resource.TestCheckResourceAttr(fwAddr, "unsupported_rules", "0"),
				expectFirewall(api, id, sys+" | in ACCEPT 22 | in ACCEPT 80,443 | in ACCEPT 1000:2000 off"),
			),
		},
		resource.TestStep{
			Config: firewallConfig(api, id, strings.Join([]string{ruleSSH, ruleWeb, ruleRange}, ",\n")),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
		// One rule changed in the middle: one PUT, nothing created or deleted.
		resource.TestStep{
			Config: firewallConfig(api, id, strings.Join([]string{ruleSSH, ruleDrop, ruleRange}, ",\n")),
			Check: resource.ComposeAggregateTestCheckFunc(
				expectFirewall(api, id, sys+" | in ACCEPT 22 | in DROP | in ACCEPT 1000:2000 off"),
				func(*terraform.State) error {
					if n := api.CallCount(http.MethodPut, "/rootserver/{id}/firewall/{pos}"); n != 1 {
						return fmt.Errorf("PUT calls = %d, want 1", n)
					}
					if n := api.CallCount(http.MethodDelete, "/rootserver/{id}/firewall/{pos}"); n != 0 {
						return fmt.Errorf("DELETE calls = %d, want 0", n)
					}
					return nil
				},
			),
		},
		// A rule added on top and the last one removed.
		resource.TestStep{
			Config: firewallConfig(api, id, strings.Join([]string{ruleWeb, ruleSSH, ruleDrop}, ",\n")),
			Check:  expectFirewall(api, id, sys+" | in ACCEPT 80,443 | in ACCEPT 22 | in DROP"),
		},
		resource.TestStep{
			ResourceName:      fwAddr,
			ImportState:       true,
			ImportStateVerify: true,
		},
	)
	// destroy removes the customer rules, the system rules stay.
	if got := fwSummary(api, id); got != sys {
		t.Errorf("after destroy: %s", got)
	}
}

// Rules the server already has are replaced on create; rules added in the
// panel later are removed again; rules with settings the provider cannot
// express are counted and replaced.
func TestAccFirewall_TakesOverAndDrift(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")
	existing := append(testapi.SystemFirewallRules(),
		map[string]any{"type": "in", "action": "ACCEPT", "proto": "tcp", "dport": "3306", "enable": 1},
	)
	api.SetFirewall(id, existing)

	accTest(t,
		resource.TestStep{
			Config: firewallConfig(api, id, ruleSSH),
			Check:  expectFirewall(api, id, sys+" | in ACCEPT 22"),
		},
		// Added in the panel: the plan removes it.
		resource.TestStep{
			PreConfig: func() {
				api.SetFirewall(id, append(api.Firewall(id), map[string]any{"type": "in", "action": "ACCEPT", "dport": "8080", "enable": 1}))
			},
			Config: firewallConfig(api, id, ruleSSH),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(fwAddr, plancheck.ResourceActionUpdate)},
			},
			Check: expectFirewall(api, id, sys+" | in ACCEPT 22"),
		},
		// Same fields plus a macro: looks equal, but unsupported_rules forces an update that replaces it.
		resource.TestStep{
			PreConfig: func() {
				rules := api.Firewall(id)
				rules[2]["macro"] = "SSH"
				api.SetFirewall(id, rules)
			},
			Config: firewallConfig(api, id, ruleSSH),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(fwAddr, plancheck.ResourceActionUpdate)},
			},
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(fwAddr, "unsupported_rules", "0"),
				expectFirewall(api, id, sys+" | in ACCEPT 22"),
				func(*terraform.State) error {
					for _, r := range api.Firewall(id) {
						if _, ok := r["macro"]; ok {
							return fmt.Errorf("macro rule still there: %v", r)
						}
					}
					return nil
				},
			),
		},
		// Empty list: no customer rules.
		resource.TestStep{
			Config: firewallConfig(api, id, ""),
			Check:  expectFirewall(api, id, sys),
		},
	)
}

// A position that moved between read and write (404) is planned again from a fresh read.
func TestAccFirewall_PositionMovedIsReplanned(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")

	accTest(t,
		resource.TestStep{Config: firewallConfig(api, id, strings.Join([]string{ruleSSH, ruleWeb}, ",\n"))},
		resource.TestStep{
			PreConfig: func() {
				api.InjectResponse(http.MethodPut, "/rootserver/{id}/firewall/{pos}", 1,
					testapi.Raw(http.StatusNotFound, map[string]any{"success": false, "message": "Firewall rule not found."}))
			},
			Config: firewallConfig(api, id, strings.Join([]string{ruleSSH, ruleDrop}, ",\n")),
			Check: resource.ComposeAggregateTestCheckFunc(
				expectFirewall(api, id, sys+" | in ACCEPT 22 | in DROP"),
				func(*terraform.State) error {
					if n := api.CallCount(http.MethodPut, "/rootserver/{id}/firewall/{pos}"); n != 2 {
						return fmt.Errorf("PUT calls = %d, want 2 (one refused, one repeated)", n)
					}
					return nil
				},
			),
		},
	)
}

func TestAccFirewall_APIValidationError(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")

	accTest(t, resource.TestStep{
		Config:      firewallConfig(api, id, `{ type = "out", action = "ACCEPT", proto = "tcp", dport = "20-30" }`),
		ExpectError: re(`(?s)Could not set the firewall rules.*VALIDATION_ERROR.*Port 25`),
	})
}

func TestAccFirewall_ServerGone(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")

	accTest(t,
		resource.TestStep{Config: firewallConfig(api, id, ruleSSH)},
		resource.TestStep{
			PreConfig:          func() { api.DeleteResource(testapi.ResourceCloudServer, id) },
			Config:             firewallConfig(api, id, ruleSSH),
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
	)
}
