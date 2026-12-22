data "openconduit_workspace_config" "main" {
  workspace_id = data.openconduit_workspace.main.id
}

output "scope_ids" {
  value = [for s in jsondecode(data.openconduit_workspace_config.main.config_json).scopes : s.id]
}
