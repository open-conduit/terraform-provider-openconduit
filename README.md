# Terraform provider for Open Conduit Cloud

Manage [Open Conduit Cloud](https://openconduit.net) as code: workspaces, and the scopes (agents and their routes), connections and secrets in them. It needs Terraform 1.11 or later.

```hcl
terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source = "open-conduit/openconduit"
    }
  }
}

# Reads the credential from OC_API_TOKEN.
provider "openconduit" {}

data "openconduit_workspaces" "all" {}
```

An owner or admin of your org issues the credential on the dashboard's **API credentials** page.

| Resource | Owns |
| --- | --- |
| [`openconduit_workspace`](docs/resources/workspace.md) | A workspace, with `deletion_protection` on by default |
| [`openconduit_scope`](docs/resources/scope.md) | One scope in a workspace's config |
| [`openconduit_connection`](docs/resources/connection.md) | One connection in a workspace's config |
| [`openconduit_secret`](docs/resources/secret.md) | One secret. Its value is write-only, so it's never in plan or state |

The provider changes only what you give it to manage: scopes and connections made in the dashboard are left alone. [The documentation](docs/index.md) covers authentication, what Terraform owns, and retries and timeouts.

Two examples to start from:

- [`examples/minimal`](examples/minimal/main.tf) makes a workspace.
- [`examples/team`](examples/team/main.tf) adds a team's scopes, connection and secrets to the workspace you got at sign-up.

## Building it

With Go and Terraform on `PATH`, `make build` writes the provider to `dist/`, and `make check` runs its tests.

## This repository

It's written by Open Conduit's release workflow, one commit for each version. Changes made here are overwritten by the next one.

[MIT licensed](LICENSE).
