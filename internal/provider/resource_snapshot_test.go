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

const snapAddr = "prepaidhost_snapshot.before"

func snapshotConfig(api *testapi.Server, serverID int64, name, description string) string {
	desc := ""
	if description != "" {
		desc = fmt.Sprintf("description = %q", description)
	}
	return providerConfig(api) + fmt.Sprintf(`
resource "prepaidhost_snapshot" "before" {
  server_id = %d
  name      = %q
  %s
}
`, serverID, name, desc)
}

func TestAccSnapshot_Lifecycle(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")
	// The task runs for three reads: Create must wait for it.
	api.With(func(st *testapi.State) { st.SnapshotTaskTicks = 3 })

	accTest(t,
		resource.TestStep{
			Config: snapshotConfig(api, id, "before-upgrade", "Vor dem Upgrade"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(snapAddr, "id", fmt.Sprintf("%d/before-upgrade", id)),
				// Proxmox's trailing newline does not leak into the state.
				resource.TestCheckResourceAttr(snapAddr, "description", "Vor dem Upgrade"),
				resource.TestCheckResourceAttrSet(snapAddr, "created_at"),
				resource.TestCheckNoResourceAttr(snapAddr, "parent"),
				resource.TestCheckResourceAttr(snapAddr, "timeout", "20m0s"),
				func(*terraform.State) error {
					if got := api.Snapshots(id); len(got) != 1 || got[0] != "before-upgrade" {
						return fmt.Errorf("snapshots = %v", got)
					}
					return nil
				},
			),
		},
		// No drift on refresh.
		resource.TestStep{
			Config: snapshotConfig(api, id, "before-upgrade", "Vor dem Upgrade"),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		},
		resource.TestStep{
			ResourceName:            snapAddr,
			ImportState:             true,
			ImportStateVerify:       true,
			ImportStateVerifyIgnore: []string{"timeout"},
		},
		// A new name replaces the snapshot.
		resource.TestStep{
			Config: snapshotConfig(api, id, "after-upgrade", ""),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(snapAddr, plancheck.ResourceActionDestroyBeforeCreate)},
			},
			Check: func(*terraform.State) error {
				if got := api.Snapshots(id); len(got) != 1 || got[0] != "after-upgrade" {
					return fmt.Errorf("snapshots = %v", got)
				}
				return nil
			},
		},
	)
	if got := api.Snapshots(id); len(got) != 0 {
		t.Errorf("snapshots after destroy = %v", got)
	}
}

// Another task on the server: the API answers ACTION_PENDING, the provider waits and retries.
func TestAccSnapshot_WaitsForRunningTask(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")
	api.StartServerTask(id, "backup", 3)

	accTest(t, resource.TestStep{
		Config: snapshotConfig(api, id, "s1", ""),
		Check: func(*terraform.State) error {
			if n := api.CallCount(http.MethodPost, "/rootserver/{id}/snapshots"); n < 2 {
				return fmt.Errorf("POST calls = %d, want a retry after ACTION_PENDING", n)
			}
			return nil
		},
	})
}

func TestAccSnapshot_TaskFails(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")
	api.With(func(st *testapi.State) { st.SnapshotTaskOutcome = "snapshot feature is not available" })

	accTest(t, resource.TestStep{
		Config:      snapshotConfig(api, id, "s1", ""),
		ExpectError: re(`(?s)did not finish.*snapshot feature is not`),
	})
}

func TestAccSnapshot_LimitAndDeletedOutside(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")
	api.UpdateResource(testapi.ResourceCloudServer, id, func(a map[string]any) { a["snapshot_limit"] = 1 })

	accTest(t,
		resource.TestStep{Config: snapshotConfig(api, id, "s1", "")},
		// Deleted outside Terraform: created again.
		resource.TestStep{
			PreConfig: func() {
				api.UpdateResource(testapi.ResourceCloudServer, id, func(a map[string]any) { delete(a, "snapshots") })
			},
			Config: snapshotConfig(api, id, "s1", ""),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(snapAddr, plancheck.ResourceActionCreate)},
			},
		},
		resource.TestStep{
			Config: snapshotConfig(api, id, "s1", "") + fmt.Sprintf(`
resource "prepaidhost_snapshot" "second" {
  server_id  = %d
  name       = "s2"
  depends_on = [prepaidhost_snapshot.before]
}
`, id),
			ExpectError: re(`SNAPSHOT_LIMIT_REACHED`),
		},
		resource.TestStep{Config: snapshotConfig(api, id, "s1", "")},
	)
}

func TestAccSnapshot_ExistingNameNeedsImport(t *testing.T) {
	api := testapi.New(t)
	id := seedCloudServer(api, "web", "cs1", "")
	api.UpdateResource(testapi.ResourceCloudServer, id, func(a map[string]any) {
		a["snapshots"] = []map[string]any{{"name": "s1", "description": nil, "created_at": "2026-12-01T00:00:00+00:00", "has_ram_state": false, "parent": nil}}
	})

	accTest(t, resource.TestStep{
		Config:      snapshotConfig(api, id, "s1", ""),
		ExpectError: re(`(?s)already exists.*import`),
	})
	if n := api.CallCount(http.MethodPost, "/rootserver/{id}/snapshots"); n != 0 {
		t.Errorf("POST calls = %d, want 0", n)
	}
}
