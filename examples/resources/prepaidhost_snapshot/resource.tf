# A disk snapshot before an upgrade. Creating waits until the hypervisor
# task has finished; destroy deletes the snapshot.
resource "prepaidhost_snapshot" "before_upgrade" {
  server_id   = prepaidhost_cloud_server.web.id
  name        = "before-upgrade"
  description = "Before the Debian 13 upgrade"
  timeout     = "30m"
}
