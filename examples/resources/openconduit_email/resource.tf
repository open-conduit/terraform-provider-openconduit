resource "openconduit_email" "this" {
  workspace_id = openconduit_workspace.staging.id
  # Who may write, besides the organisation's members.
  senders = ["ana@example.com", "partner.example"]
}

output "email_address" {
  value = openconduit_email.this.address
}
