terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source  = "open-conduit/openconduit"
      version = "~> 0.3"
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
  workspace_id          = openconduit_workspace.acme.id
  repository            = "acme/web"
  starters              = ["issue-to-pr", "pr-review", "ci-fixer"]
  reviewed_authors      = ["dependabot[bot]"]
  readable_repositories = [openconduit_github_repository.shared.repository]
}

resource "openconduit_github_repository" "shared" {
  workspace_id = openconduit_workspace.acme.id
  repository   = "acme/shared"
}

resource "openconduit_github" "acme" {
  workspace_id           = openconduit_github_repository.web.workspace_id
  allow_workflow_changes = false
}

resource "openconduit_slack" "acme" {
  workspace_id       = openconduit_workspace.acme.id
  listen_to_external = true # people from outside, in channels you share
}

resource "openconduit_email" "acme" {
  workspace_id = openconduit_workspace.acme.id
  senders      = ["example.com"] # who may write, besides your team
}

output "email_address" {
  value = openconduit_email.acme.address
}
