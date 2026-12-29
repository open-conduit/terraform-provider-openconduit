# Sorts each issue somebody labels "triage".
resource "openconduit_scope" "triage" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "triage"
  name         = "Triage"

  agents = {
    sorter = {
      model        = "claude-haiku-5-5"
      repository   = openconduit_github_repository.web.repository
      instructions = "Say in a comment which part of the code the issue is about, and what's missing from it."
      may          = ["comment"]
    }
  }

  triggers = [
    { agent = "sorter", issues = { labels = ["triage"] } },
  ]
}
