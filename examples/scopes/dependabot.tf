# Fixes Dependabot's pull requests in one repository when their checks fail.
resource "openconduit_scope" "upgrades" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "upgrades"
  name         = "Upgrades"

  agents = {
    fixer = {
      repository   = openconduit_github_repository.web.repository
      instructions = <<-EOT
        Fix what stops the pull request's checks from passing, and push it.
        If the upgrade isn't worth it, comment why, and leave it.
      EOT
      may          = ["push", "comment"]
    }
  }

  triggers = [
    { agent = "fixer", pull_requests = { authors = ["dependabot[bot]"] } },
  ]
}
