output "ipv4" {
  description = "Public IPv4 for SSH."
  value       = upcloud_server.research.network_interface[0].ip_address
}

output "s3_endpoint" {
  description = "Use as RESEARCH_S3_ENDPOINT."
  value       = "https://${one([for e in upcloud_managed_object_storage.research.endpoint : e.domain_name if e.type == "public" && e.mode != "static-website"])}"
}

output "s3_access_key" {
  description = "Use as RESEARCH_S3_ACCESS_KEY."
  value       = upcloud_managed_object_storage_user_access_key.research.access_key_id
  sensitive   = true
}

output "s3_secret_key" {
  description = "Use as RESEARCH_S3_SECRET_KEY."
  value       = upcloud_managed_object_storage_user_access_key.research.secret_access_key
  sensitive   = true
}
