# Answers in #help, and has the agent of another scope do the code work.
resource "openconduit_scope" "help" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "help"
  name         = "Help"

  agents = {
    answers = {
      repositories = [{ repository = openconduit_github_repository.web.repository }]
      instructions = "Answer the question, from the code. Hand over anything that needs a change."
      hands_to     = ["${openconduit_scope.upgrades.scope_id}/fixer"]
    }
  }

  triggers = [
    { agent = "answers", slack = { channel = "#help" } },
  ]
}
