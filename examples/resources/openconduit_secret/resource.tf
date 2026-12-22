variable "openrouter_key" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "openconduit_secret" "openrouter" {
  workspace_id = openconduit_workspace.staging.id
  name         = "platform-openrouter"
  value_wo     = var.openrouter_key
  # Change to send the value again, when you rotate it.
  value_wo_version = "2026-12"
}
