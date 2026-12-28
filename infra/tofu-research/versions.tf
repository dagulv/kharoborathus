terraform {
  required_version = ">= 1.8.0"

  required_providers {
    upcloud = {
      source = "UpCloudLtd/upcloud"
      # 5.50 added the endpoint mode that outputs.tf reads.
      version = "~> 5.50"
    }
  }

  encryption {
    key_provider "pbkdf2" "state" {
      passphrase = var.state_passphrase
    }

    method "aes_gcm" "state" {
      keys = key_provider.pbkdf2.state
    }

    state {
      method   = method.aes_gcm.state
      enforced = true
    }

    plan {
      method   = method.aes_gcm.state
      enforced = true
    }
  }
}

# Credentials come from UPCLOUD_TOKEN. The provider still marks token auth experimental.
provider "upcloud" {}
