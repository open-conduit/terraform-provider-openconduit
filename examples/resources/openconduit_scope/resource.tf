resource "openconduit_scope" "platform" {
  workspace_id = openconduit_workspace.staging.id
  scope_id     = "platform"
  definition = jsonencode({
    name = "Platform team"
    authorization = {
      connections = []
      operations  = ["read_context", "declare_outcome"]
      read_scopes = []
    }
    secret_refs = { openrouter = openconduit_secret.openrouter.reference }
    bindings = [{
      name         = "triage"
      executor     = "chat-completions"
      requires     = { toolbelt = "sdk" }
      operations   = ["read_context", "declare_outcome"]
      secret_names = ["openrouter"]
      config = {
        base_url       = "https://openrouter.ai/api/v1"
        model          = "anthropic/claude-haiku-5.5"
        api_key_secret = "openrouter"
      }
    }]
  })
}
