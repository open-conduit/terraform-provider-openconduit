# Checks each deploy another service tells it of, and publishes a package.
resource "openconduit_scope" "deploys" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "deploys"
  name         = "Deploys"

  agents = {
    checker = {
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push"] }]
      playbook     = "docs/agents/deploys.md" # in the repository
      secrets      = { NPM_TOKEN = openconduit_secret.npm.name }
      hosts        = ["registry.npmjs.org"]
      runner       = { cpu = 2, memory_gb = 8 }
    }
  }

  triggers = [{
    agent = "checker"
    webhook = {
      name         = "deploys"
      delivery_key = "header:X-Delivery"
      signature    = { secret = openconduit_secret.deploys.name, header = "X-Signature" }
    }
  }]

  at_once = 1
  budgets = [{ max = 20, period = "week" }]
}

# Where the service sends to.
output "deploys_url" {
  value     = openconduit_scope.deploys.webhook_urls["deploys"]
  sensitive = true
}
