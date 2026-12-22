resource "openconduit_connection" "github" {
  workspace_id  = openconduit_workspace.staging.id
  connection_id = "platform-github"
  definition = jsonencode({
    type        = "github"
    config      = { auth = "token" }
    secret_refs = { token = openconduit_secret.github.reference }
  })
}
