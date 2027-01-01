# Terraform provider for Open Conduit Cloud

Manage [Open Conduit Cloud](https://openconduit.net) as code: agents of your own, with what starts them and what they may do, and the workspace they are in, with Claude Code, your repositories, Slack and Email. It needs Terraform 1.11 or later.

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
| [`openconduit_claude_code`](docs/resources/claude_code.md) | What agents sign in to Claude with. Its token is write-only |
| [`openconduit_github_repository`](docs/resources/github_repository.md) | A repository your agents work on, and its starters |
| [`openconduit_github`](docs/resources/github.md) | Whether agents may change workflow files |
| [`openconduit_slack`](docs/resources/slack.md) | Who agents listen to in Slack |
| [`openconduit_email`](docs/resources/email.md) | The workspace's Email |
| [`openconduit_scope`](docs/resources/scope.md) | Agents of your own: what starts them, what they do and what they may do |
| [`openconduit_connection`](docs/resources/connection.md) | One connection in a workspace's config |
| [`openconduit_secret`](docs/resources/secret.md) | One secret. Its value is write-only, so it's never in plan or state |

The provider changes only what you give it to manage: what's set up in the dashboard is left alone. [The documentation](docs/index.md) covers authentication, what Terraform owns, and retries and timeouts.

Where to start:

- [`examples/own-agent`](examples/own-agent/main.tf) sets up a workspace and an agent that works on your code.
- [`examples/scopes`](examples/scopes) has an agent for each thing that can start one.
- [`examples/complete`](examples/complete/main.tf) sets up a whole workspace.
- [`examples/minimal`](examples/minimal/main.tf) makes a workspace.
- [`examples/team`](examples/team/main.tf) adds a team's raw config, connection and secrets to the workspace you got at sign-up.

## Building it

With Go and Terraform on `PATH`, `make build` writes the provider to `dist/`, and `make check` runs its tests.

## This repository

It's written by Open Conduit's release workflow, one commit for each version. Changes made here are overwritten by the next one.

[MIT licensed](LICENSE). Made by [Intellicution](https://intellicution.com/).
