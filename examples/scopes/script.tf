# Looks every hour whether a certificate is about to expire, and calls an agent
# only when one is.
resource "openconduit_scope" "certificates" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "certificates"
  name         = "Certificates"

  scripts = {
    expiry = {
      run   = templatefile("${path.module}/check-expiry.sh", { host = "www.example.com" })
      calls = "fixer"
    }
  }

  agents = {
    fixer = {
      repository   = openconduit_github_repository.web.repository
      instructions = "Find out why the certificate didn't renew, and open a pull request that fixes it."
      may          = ["push", "open_pull_requests"]
    }
  }

  triggers = [
    { script = "expiry", schedule = { cron = "7 * * * *" } },
  ]
}
