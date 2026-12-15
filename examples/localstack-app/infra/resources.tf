resource "aws_s3_bucket" "assets" {
  bucket        = "${local.name}-assets"
  force_destroy = true
}

resource "aws_s3_bucket_public_access_block" "assets" {
  bucket                  = aws_s3_bucket.assets.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# Health contract: oprelease.health.json requires this object to exist.
resource "aws_s3_object" "healthz" {
  bucket       = aws_s3_bucket.assets.id
  key          = "healthz.json"
  content      = jsonencode({ status = "ok", app = local.name })
  content_type = "application/json"
}

resource "aws_sqs_queue" "orders" {
  name                      = "${local.name}-orders"
  sqs_managed_sse_enabled   = true
  message_retention_seconds = 345600
}

resource "aws_dynamodb_table" "orders" {
  name         = "${local.name}-orders"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "id"

  attribute {
    name = "id"
    type = "S"
  }
}

output "bucket" { value = aws_s3_bucket.assets.id }
output "queue_url" { value = aws_sqs_queue.orders.url }
output "table" { value = aws_dynamodb_table.orders.name }
