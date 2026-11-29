terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 5.0" }
  }
}

# Credentials come from ~/.aws/credentials (Learner Lab session), never from this repo.
provider "aws" {
  region = var.region
  default_tags {
    tags = { Project = var.project, Course = "CS6650" }
  }
}

data "aws_availability_zones" "available" {
  state = "available"
}

locals {
  name = var.project
  azs  = slice(data.aws_availability_zones.available.names, 0, 2)
}
