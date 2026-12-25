terraform {
  required_version = ">= 1.10"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
  }
}

provider "aws" {
  region = var.control_region
  default_tags {
    tags = { project = "tidegate", managed-by = "terraform" }
  }
}
