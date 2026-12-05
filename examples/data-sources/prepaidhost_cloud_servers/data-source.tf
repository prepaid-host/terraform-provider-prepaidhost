# All cloud servers of the account.
data "prepaidhost_cloud_servers" "all" {}

output "cloud_server_names" {
  value = { for s in data.prepaidhost_cloud_servers.all.servers : s.id => s.name }
}
