# Warn on every plan when the balance lasts less than three days.
data "prepaidhost_cloud_usage" "this" {}

check "cloud_balance" {
  assert {
    condition     = data.prepaidhost_cloud_usage.this.runtime_hours == null || data.prepaidhost_cloud_usage.this.runtime_hours >= 72
    error_message = "The balance covers the cloud servers for less than 72 hours; top it up in the customer panel."
  }
}
