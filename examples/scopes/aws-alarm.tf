# Looks into a CloudWatch alarm in the code, and opens a pull request.
resource "openconduit_scope" "alarms" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "alarms"
  name         = "Alarms"

  agents = {
    investigator = {
      repository   = openconduit_github_repository.web.repository
      instructions = "Find what in the code set the alarm off. Open a pull request that fixes it."
      may          = ["push", "open_pull_requests"]
    }
  }

  triggers = [{ agent = "investigator", aws_sns = {} }]
}

# Subscribe the alarms' SNS topic to it, over HTTPS.
output "alarms_url" {
  value     = openconduit_scope.alarms.aws_sns_url
  sensitive = true
}
