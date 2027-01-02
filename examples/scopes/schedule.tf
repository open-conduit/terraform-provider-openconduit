# Posts what happened yesterday in #ops, every weekday morning.
resource "openconduit_scope" "standup" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "standup"
  name         = "Stand-up"

  agents = {
    reporter = {
      repositories = [{ repository = openconduit_github_repository.web.repository }]
      instructions = "Post what was merged since the last weekday, in five lines at most."
      posts_in     = ["#ops"]
    }
  }

  triggers = [
    { agent = "reporter", schedule = { cron = "0 9 * * 1-5", time_zone = "Europe/London" } },
  ]
}
