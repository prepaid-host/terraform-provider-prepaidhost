# Find the image id of Debian 12 instead of hard-coding it.
data "prepaidhost_cloud_images" "debian" {
  name = "Debian 12"

  lifecycle {
    postcondition {
      condition     = length(self.ids) == 1
      error_message = "Expected exactly one Debian 12 image."
    }
  }
}

resource "prepaidhost_cloud_server" "web" {
  server_type = "cs2"
  image_id    = data.prepaidhost_cloud_images.debian.ids[0]
}

# All Ubuntu images.
data "prepaidhost_cloud_images" "ubuntu" {
  name_regex = "^Ubuntu"
}
