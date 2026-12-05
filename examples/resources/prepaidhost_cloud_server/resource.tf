# A cloud server billed per started hour from the prepaid balance.
# destroy deletes it immediately; billing ends with the current hour.
resource "prepaidhost_ssh_key" "laptop" {
  name       = "Laptop"
  public_key = file("~/.ssh/id_ed25519.pub")
}

resource "prepaidhost_cloud_server" "web" {
  name        = "web-01"
  server_type = "cs2" # 2 vCPU / 4 GB RAM / 60 GB NVMe; a bigger type resizes in place (restart)
  location    = "fra1"
  image_id    = 72 # see GET /api/cloud/images
  ssh_key_ids = [prepaidhost_ssh_key.laptop.id]

  user_data = <<-CLOUDINIT
    #cloud-config
    packages: [nginx]
  CLOUDINIT
}

output "web_ipv4" {
  value = prepaidhost_cloud_server.web.ipv4[0]
}
