# A cloud server created elsewhere (e.g. in the customer panel), looked up by name.
data "prepaidhost_cloud_server" "build" {
  name = "build-01"
}

output "build_ipv4" {
  value = data.prepaidhost_cloud_server.build.ipv4
}

output "build_costs_this_month" {
  value = data.prepaidhost_cloud_server.build.billing.month_to_date
}
