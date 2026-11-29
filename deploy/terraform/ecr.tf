# One image repository per binary. The Dockerfile builds either one with
# --build-arg APP=gateway|mockllm.

resource "aws_ecr_repository" "app" {
  for_each             = toset(["gateway", "mockllm"])
  name                 = "${local.name}/${each.key}"
  image_tag_mutability = "MUTABLE" # the push script re-tags :latest
  force_delete         = true      # let terraform destroy remove repos that still hold images
}

# Keep only the last 5 images per repo so storage stays near zero.
resource "aws_ecr_lifecycle_policy" "app" {
  for_each   = aws_ecr_repository.app
  repository = each.value.name
  policy = jsonencode({
    rules = [{
      rulePriority = 1
      description  = "keep last 5 images"
      selection    = { tagStatus = "any", countType = "imageCountMoreThan", countNumber = 5 }
      action       = { type = "expire" }
    }]
  })
}
