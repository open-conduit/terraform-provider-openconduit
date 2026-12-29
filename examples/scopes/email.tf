# Answers what customers forward to the workspace's address.
resource "openconduit_scope" "inbox" {
  workspace_id = openconduit_email.acme.workspace_id
  scope_id     = "inbox"
  name         = "Inbox"

  agents = {
    replies = { instructions = file("${path.module}/inbox.md") }
  }

  triggers = [{ agent = "replies", email = {} }]
}
