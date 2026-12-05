# Changelog

All notable changes to this provider. Versions follow [Semantic Versioning](https://semver.org). The release process is in [RELEASING.md](RELEASING.md).

## 0.3.0 (unreleased)

FEATURES:

* **New Resource:** `prepaidhost_firewall` — the complete, ordered rule list of one cloud or root server. Rules not in the configuration are removed; `destroy` removes all customer rules (the platform's system rules always stay). The API addresses rules by position, so the provider re-reads the rules before every single write and plans the next step from that read; positions shifting in between never hit the wrong rule. Rules with settings the provider cannot express (macro, interface, logging, ICMP type) are counted in `unsupported_rules` and replaced. `firewall_enabled`, `policy_in` and `policy_out` are read-only. Needs `rootserver:firewall:read` and `rootserver:firewall:write`.
* **New Resource:** `prepaidhost_snapshot` — disk snapshot of a cloud or root server. Create and delete wait for the server's task (configurable `timeout`, default 20 minutes) and retry while another task runs. Changing `name` or `description` takes a new snapshot. Needs `rootserver:snapshot:read`, `rootserver:snapshot:write` and (for the task status) `rootserver:read`.
* **New Resource:** `prepaidhost_rdns` — PTR record of one IPv4 or IPv6 address of a server. `destroy` resets IPv4 to the platform default and removes IPv6. Needs `rootserver:network:read` and `rootserver:network:write`.
* **New Data Sources:** `prepaidhost_cloud_server_types`, `prepaidhost_cloud_locations`, `prepaidhost_cloud_images` (filter by `name`, `name_regex`, `os_family`), `prepaidhost_cloud_server` (by `id` or `name`), `prepaidhost_cloud_servers` and `prepaidhost_cloud_usage`.

ENHANCEMENTS:

* `prepaidhost_cloud_server`: changing `server_type` now **resizes the server in place** (`POST /cloud/servers/{id}/resize`, restart included; the new hourly price applies from the next full hour) instead of replacing it. A type with a smaller disk than the server still replaces it — the plan shows which of the two happens.
* API errors of endpoints that answer `{"success":false,"message":"..."}` now show that message.

NOTES:

* IPv6 reverse DNS records are listed by the API without their address at the moment, so a changed or removed IPv6 record is not detected; IPv4 records are.

## 0.2.0 (December 4, 2026)

FEATURES:

* **New Resource:** `prepaidhost_cloud_server` — billed per started hour from the balance; `destroy` deletes immediately; billing ends with the current hour. Creates with an `Idempotency-Key`, so a retried apply never buys a second server. Needs the `cloud:write` scope.

## 0.1.0 (October 26, 2026)

First release.

FEATURES:

* **New Resource:** `prepaidhost_ssh_key`
* **New Resource:** `prepaidhost_domain_contact`
* **New Resource:** `prepaidhost_vserver` (root packets and custom servers; destroy cancels without refund)
* **New Resource:** `prepaidhost_domain` (register; transfers are not available through the API)
* **New Resource:** `prepaidhost_dns_record`
* **New Data Source:** `prepaidhost_catalog`
* **New Data Source:** `prepaidhost_balance`

NOTES:

* Creating a `prepaidhost_vserver` or `prepaidhost_domain` charges the prepaid balance. `max_price` caps the order total; a repeated `apply` after an abort does not buy twice.
* `destroy` cancels (auto-renew off, runs until `expires_at`, no refund). The same configuration applied again before expiry takes the resource over without a new purchase.
* Works with Terraform and OpenTofu (`source = "prepaid-host/prepaidhost"`).
* The API's rate limit (HTTP 429) is waited out for reads, quotes and orders, following `Retry-After`; other writes are not repeated.
* The provider checks the endpoint once when it starts and fails with a clear error if it does not answer like the Prepaid-Host API, so a wrong `endpoint` never removes resources from the state.
