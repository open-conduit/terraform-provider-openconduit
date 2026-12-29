resource "openconduit_github_repository" "web" {
  workspace_id     = openconduit_workspace.staging.id
  repository       = "acme/web"
  starters         = ["issue-to-pr", "pr-review", "ci-fixer"]
  reviewed_authors = ["dependabot[bot]"]
  # By the resource, so that it's added first.
  readable_repositories = [openconduit_github_repository.shared.repository]
}

resource "openconduit_github_repository" "shared" {
  workspace_id = openconduit_workspace.staging.id
  repository   = "acme/shared"
}
