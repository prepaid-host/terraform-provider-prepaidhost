# Locations a cloud server can be created in.
data "prepaidhost_cloud_locations" "all" {}

output "locations" {
  value = data.prepaidhost_cloud_locations.all.locations[*].id
}
