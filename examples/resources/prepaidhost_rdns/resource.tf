# PTR record of the first IPv4 address of a cloud server, e.g. for a mail server.
resource "prepaidhost_cloud_server" "mail" {
  name        = "mail-01"
  server_type = "cs2"
  image_id    = 72
}

resource "prepaidhost_rdns" "mail" {
  server_id = prepaidhost_cloud_server.mail.id
  address   = prepaidhost_cloud_server.mail.ipv4[0]
  hostname  = "mail.example.com"
}
