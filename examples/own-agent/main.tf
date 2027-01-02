terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source  = "open-conduit/openconduit"
      version = "~> 0.6"
    }
  }
}

variable "claude_token" { # from claude setup-token, or an Anthropic API key
  type      = string
  sensitive = true
  ephemeral = true
}

resource "openconduit_workspace" "acme" {
  name = "Acme"
  slug = "acme"
}

resource "openconduit_claude_code" "acme" {
  workspace_id = openconduit_workspace.acme.id
  token_wo     = var.claude_token
}

resource "openconduit_github_repository" "web" {
  workspace_id = openconduit_workspace.acme.id
  repository   = "acme/web"
}

# Fixes Dependabot's pull requests in one repository when their checks fail.
resource "openconduit_scope" "upgrades" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "upgrades"
  name         = "Upgrades"

  agents = {
    fixer = {
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push", "comment"] }]
      instructions = <<-EOT
        Fix what stops the pull request's checks from passing, and push it.
        If the upgrade isn't worth it, comment why, and leave it.
      EOT
    }
  }

  triggers = [
    { agent = "fixer", pull_requests = { authors = ["dependabot[bot]"] } },
  ]
}
