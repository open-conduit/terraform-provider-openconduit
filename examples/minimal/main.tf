# The smallest useful configuration: one workspace, made and owned by
# Terraform. The credential comes from the environment:
#
#   export OC_API_TOKEN=occ_…   # an org-wide admin credential
#   terraform init && terraform apply
#
# An org may have one workspace by default, and sign-up already made it. Give
# its name, and Terraform takes that one over instead of making another. For
# its repositories, Slack and Email too, see ../complete.

terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source  = "open-conduit/openconduit"
      version = "~> 0.3"
    }
  }
}

provider "openconduit" {}

variable "name" {
  type    = string
  default = "Staging"
}

variable "deletion_protection" {
  description = "Leave true for anything you'd miss: destroying a workspace destroys everything in it."
  type        = bool
  default     = true
}

resource "openconduit_workspace" "this" {
  name                = var.name
  deletion_protection = var.deletion_protection
}

output "workspace_id" {
  value = openconduit_workspace.this.id
}

output "workspace_slug" {
  value = openconduit_workspace.this.slug
}
