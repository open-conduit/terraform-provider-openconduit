# A team's configuration on the workspace it signed up with. Sign-up, Connect
# OpenRouter, Connect GitHub and the starters stay in the dashboard; this
# adds the team's own agents beside them and owns only what it declares:
#
# - the workspace is read, not managed, so destroying this configuration
#   never deletes it;
# - each scope and connection here is one element of the workspace's config;
#   platform settings and everything made in the dashboard are left alone;
# - the API key is write-only: it is never in the plan, the state or a log.
#
#   export OC_API_TOKEN=occ_…                  # an admin credential
#   export TF_VAR_openrouter_key=sk-or-…       # from your secret manager
#   terraform init && terraform apply -var workspace_slug=acme

terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source  = "open-conduit/openconduit"
      version = "~> 0.1"
    }
  }
}

provider "openconduit" {}

variable "workspace_slug" {
  description = "The workspace sign-up made (its subdomain)."
  type        = string
}

variable "openrouter_key" {
  description = "The team's OpenRouter key. Ephemeral: Terraform keeps it nowhere."
  type        = string
  sensitive   = true
  ephemeral   = true
}

variable "openrouter_key_version" {
  description = "Change this to send openrouter_key again, when you rotate it."
  type        = string
  default     = "1"
}

data "openconduit_workspace" "main" {
  slug = var.workspace_slug
}

resource "openconduit_secret" "openrouter" {
  workspace_id     = data.openconduit_workspace.main.id
  name             = "platform-openrouter"
  value_wo         = var.openrouter_key
  value_wo_version = var.openrouter_key_version
}

variable "github_token" {
  description = "A GitHub token for the platform team's own repositories. Ephemeral, like the key."
  type        = string
  sensitive   = true
  ephemeral   = true
}

resource "openconduit_secret" "github" {
  workspace_id = data.openconduit_workspace.main.id
  name         = "platform-github-token"
  value_wo     = var.github_token
}

# A connection of the team's own: GitHub with a token, beside the GitHub App
# connection the dashboard's Connect GitHub makes (which stays the
# dashboard's, as installing the App needs a person's consent).
resource "openconduit_connection" "github" {
  workspace_id  = data.openconduit_workspace.main.id
  connection_id = "platform-github"
  definition = jsonencode({
    type   = "github"
    config = { auth = "token" }
    secret_refs = {
      token = openconduit_secret.github.reference
    }
  })
}

locals {
  operations = ["read_context", "wait", "declare_outcome"]
}

# The platform team's scope: a triage agent on OpenRouter.
resource "openconduit_scope" "platform" {
  workspace_id = data.openconduit_workspace.main.id
  scope_id     = "platform"
  definition = jsonencode({
    name = "Platform team"
    authorization = {
      connections = []
      operations  = local.operations
      read_scopes = []
    }
    secret_refs = {
      openrouter = openconduit_secret.openrouter.reference
    }
    bindings = [
      {
        name         = "triage"
        executor     = "chat-completions"
        requires     = { toolbelt = "sdk" }
        operations   = local.operations
        secret_names = ["openrouter"]
        config = {
          base_url       = "https://openrouter.ai/api/v1"
          model          = "anthropic/claude-haiku-5.5"
          api_key_secret = "openrouter"
          max_rounds     = 10
        }
      },
    ]
  })
}

# A second team with its own scope, so their Work, secrets and agents are
# kept apart.
resource "openconduit_scope" "data" {
  workspace_id = data.openconduit_workspace.main.id
  scope_id     = "data-team"
  definition = jsonencode({
    name = "Data team"
    authorization = {
      connections = []
      operations  = ["read_context", "declare_outcome"]
      read_scopes = []
    }
    secret_refs = {
      openrouter = openconduit_secret.openrouter.reference
    }
    bindings = [
      {
        name         = "analyst"
        executor     = "chat-completions"
        requires     = { toolbelt = "sdk" }
        operations   = ["read_context", "declare_outcome"]
        secret_names = ["openrouter"]
        config = {
          base_url       = "https://openrouter.ai/api/v1"
          model          = "anthropic/claude-sonnet-5.5"
          api_key_secret = "openrouter"
        }
      },
    ]
  })
}

output "workspace_id" {
  value = data.openconduit_workspace.main.id
}
