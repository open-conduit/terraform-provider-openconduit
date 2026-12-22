data "openconduit_workspaces" "all" {}

output "workspace_slugs" {
  value = [for w in data.openconduit_workspaces.all.workspaces : w.slug]
}
