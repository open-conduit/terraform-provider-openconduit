resource "openconduit_github" "this" {
  # By a repository, so that the workspace has one first.
  workspace_id           = openconduit_github_repository.web.workspace_id
  allow_workflow_changes = false
}
