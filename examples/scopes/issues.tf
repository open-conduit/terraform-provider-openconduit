# Sorts each issue somebody labels "triage".
resource "openconduit_scope" "triage" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "triage"
  name         = "Triage"

  agents = {
    sorter = {
      model        = "claude-haiku-5-5"
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["comment"] }]
      instructions = "Say in a comment which part of the code the issue is about, and what's missing from it."
    }
  }

  triggers = [
    { agent = "sorter", issues = { labels = ["triage"] } },
  ]
}
