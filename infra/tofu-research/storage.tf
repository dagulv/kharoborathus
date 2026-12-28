resource "upcloud_managed_object_storage" "research" {
  name              = "kharo-research"
  region            = "europe-3"
  configured_status = "started"

  network {
    family = "IPv4"
    name   = "public"
    type   = "public"
  }

  lifecycle {
    prevent_destroy = true
  }
}

resource "upcloud_managed_object_storage_bucket" "research" {
  service_uuid = upcloud_managed_object_storage.research.id
  name         = "kharoborathus-research"

  # The provider deletes a bucket even when it holds objects.
  lifecycle {
    prevent_destroy = true
  }
}

resource "upcloud_managed_object_storage_user" "research" {
  service_uuid = upcloud_managed_object_storage.research.id
  username     = "research"
}

# The secret is only returned at creation, so an imported key has none.
resource "upcloud_managed_object_storage_user_access_key" "research" {
  service_uuid = upcloud_managed_object_storage.research.id
  username     = upcloud_managed_object_storage_user.research.username
  status       = "Active"
}

resource "upcloud_managed_object_storage_policy" "research" {
  service_uuid = upcloud_managed_object_storage.research.id
  name         = "research-read-write"
  document = urlencode(jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["s3:GetObject", "s3:PutObject"]
        Resource = "arn:aws:s3:::${upcloud_managed_object_storage_bucket.research.name}/*"
      },
      {
        Effect   = "Allow"
        Action   = ["s3:ListBucket"]
        Resource = "arn:aws:s3:::${upcloud_managed_object_storage_bucket.research.name}"
      }
    ]
  }))
}

resource "upcloud_managed_object_storage_user_policy" "research" {
  service_uuid = upcloud_managed_object_storage.research.id
  username     = upcloud_managed_object_storage_user.research.username
  name         = upcloud_managed_object_storage_policy.research.name
}
