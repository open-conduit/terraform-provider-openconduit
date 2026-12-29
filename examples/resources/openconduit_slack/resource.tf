resource "openconduit_slack" "this" {
  workspace_id       = openconduit_workspace.staging.id
  listen_to_external = true
}
