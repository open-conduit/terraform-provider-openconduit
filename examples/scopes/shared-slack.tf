# Answers customers in #acme-support, a channel shared with their Slack.
resource "openconduit_scope" "support" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "support"
  name         = "Support"

  agents = {
    support = {
      instructions = "Answer the customer's question about our product. If you don't know, say that someone will reply."
    }
  }

  triggers = [
    { agent = "support", slack = { channel = "#acme-support", every_message = true, listen_to_external = true } },
  ]
}
