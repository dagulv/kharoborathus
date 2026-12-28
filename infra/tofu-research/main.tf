resource "upcloud_server" "research" {
  hostname = var.hostname
  zone     = var.zone
  plan     = var.plan

  # Required by cloud-init based templates.
  metadata  = true
  user_data = file("${path.module}/cloud-init.yaml")

  template {
    storage = "Ubuntu Server 24.04 LTS (Noble Numbat)"
    size    = var.storage_size
    tier    = "standard"
    # Free, and backups inherit it. It forces a replacement, which prevent_destroy blocks, so it is set from the start.
    encrypt = true
  }

  network_interface {
    type = "public"
  }

  login {
    user              = "deploy"
    keys              = [var.ssh_public_key]
    create_password   = false
    password_delivery = "none"
  }

  simple_backup {
    plan = "daily"
    time = "0300"
  }

  labels = {
    app = "kharo-research"
  }

  # Postgres lives on this disk, and user_data and login force a replacement in the provider.
  lifecycle {
    prevent_destroy = true
    ignore_changes  = [user_data, login]
  }
}
