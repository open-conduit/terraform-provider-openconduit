resource "openconduit_workspace" "staging" {
  name = "Staging"
  # On by default: destroying a workspace destroys everything in it.
  deletion_protection = true
}
