variable "claude_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "openconduit_claude_code" "this" {
  workspace_id = openconduit_workspace.staging.id
  token_wo     = var.claude_token
  # Change to send the token again, when you renew it.
  token_wo_version = "2026-12"
}
