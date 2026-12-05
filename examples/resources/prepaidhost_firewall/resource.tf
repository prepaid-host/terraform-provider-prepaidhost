# The complete rule list of a cloud server, in order (first match wins).
# Rules not listed here are removed by the next apply; destroy removes all
# customer rules. The platform's system rules always stay in front.
resource "prepaidhost_firewall" "web" {
  server_id = prepaidhost_cloud_server.web.id

  rules = [
    {
      type    = "in"
      action  = "ACCEPT"
      proto   = "tcp"
      dport   = "22"
      source  = "203.0.113.10"
      comment = "SSH from the office"
    },
    {
      type   = "in"
      action = "ACCEPT"
      proto  = "tcp"
      dport  = "80,443"
    },
    {
      type    = "in"
      action  = "ACCEPT"
      proto   = "udp"
      dport   = "60000:61000"
      comment = "mosh, switched off for now"
      enabled = false
    },
  ]

  lifecycle {
    postcondition {
      condition     = self.firewall_enabled
      error_message = "The firewall of the server is switched off; switch it on in the customer panel."
    }
  }
}
