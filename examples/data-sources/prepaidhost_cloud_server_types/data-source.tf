# Cloud server types with their hourly and monthly prices.
data "prepaidhost_cloud_server_types" "all" {}

# Only the memory-optimised family (4 GB RAM per vCPU).
data "prepaidhost_cloud_server_types" "memory" {
  family = "m"
}

output "hourly_prices" {
  value = { for t in data.prepaidhost_cloud_server_types.all.server_types : t.id => t.price_hourly }
}
