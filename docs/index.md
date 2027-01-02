---
page_title: "Open Conduit Cloud Provider"
description: |-
  Set up Open Conduit Cloud workspaces as code: Claude Code, repositories and their starters, Slack, Email, and agents of your own.
---

# Open Conduit Cloud Provider

Set up [Open Conduit Cloud](https://openconduit.net) as code: agents of your own, with what starts them and what they may do, and the workspace they are in, with Claude Code, your repositories, Slack and Email. The provider uses the public Cloud API, v1, with a machine credential.

Work (the tasks agents run) is not modelled: it is transient. Submit and follow it with the API or the CLI.

Requires Terraform 1.11 or later (secrets use write-only attributes).

## An agent of your own

A workspace, a repository, and an agent that works on its code when something starts it:

```terraform
terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source  = "open-conduit/openconduit"
      version = "~> 0.6"
    }
  }
}

variable "claude_token" { # from claude setup-token, or an Anthropic API key
  type      = string
  sensitive = true
  ephemeral = true
}

resource "openconduit_workspace" "acme" {
  name = "Acme"
  slug = "acme"
}

resource "openconduit_claude_code" "acme" {
  workspace_id = openconduit_workspace.acme.id
  token_wo     = var.claude_token
}

resource "openconduit_github_repository" "web" {
  workspace_id = openconduit_workspace.acme.id
  repository   = "acme/web"
}

# Fixes Dependabot's pull requests in one repository when their checks fail.
resource "openconduit_scope" "upgrades" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "upgrades"
  name         = "Upgrades"

  agents = {
    fixer = {
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push", "comment"] }]
      instructions = <<-EOT
        Fix what stops the pull request's checks from passing, and push it.
        If the upgrade isn't worth it, comment why, and leave it.
      EOT
    }
  }

  triggers = [
    { agent = "fixer", pull_requests = { authors = ["dependabot[bot]"] } },
  ]
}
```

[`openconduit_scope`](resources/scope.md) has an example of each trigger: issues, pull requests, Slack, a schedule, email, an AWS alarm and a webhook.

## The dashboard's steps

The starters, Slack and Email, as the dashboard sets them up:

```terraform
terraform {
  required_version = ">= 1.11"
  required_providers {
    openconduit = {
      source  = "open-conduit/openconduit"
      version = "~> 0.3"
    }
  }
}

variable "claude_token" { # from claude setup-token, or an Anthropic API key
  type      = string
  sensitive = true
  ephemeral = true
}

resource "openconduit_workspace" "acme" {
  name = "Acme"
  slug = "acme"
}

resource "openconduit_claude_code" "acme" {
  workspace_id = openconduit_workspace.acme.id
  token_wo     = var.claude_token
}

resource "openconduit_github_repository" "web" {
  workspace_id          = openconduit_workspace.acme.id
  repository            = "acme/web"
  starters              = ["issue-to-pr", "pr-review", "ci-fixer"]
  reviewed_authors      = ["dependabot[bot]"]
  readable_repositories = [openconduit_github_repository.shared.repository]
}

resource "openconduit_github_repository" "shared" {
  workspace_id = openconduit_workspace.acme.id
  repository   = "acme/shared"
}

resource "openconduit_github" "acme" {
  workspace_id           = openconduit_github_repository.web.workspace_id
  allow_workflow_changes = false
}

resource "openconduit_slack" "acme" {
  workspace_id       = openconduit_workspace.acme.id
  listen_to_external = true # people from outside, in channels you share
}

resource "openconduit_email" "acme" {
  workspace_id = openconduit_workspace.acme.id
  senders      = ["example.com"] # who may write, besides your team
}

output "email_address" {
  value = openconduit_email.acme.address
}
```

Two steps need a person, once each, in the browser: installing our GitHub App, and adding the app to Slack. The first `terraform apply` sets up everything else and stops with a link to each. Follow them, apply again, and it finishes.

## Authentication

Issue a machine credential as an owner or admin of the org, on the dashboard's **API credentials** page. Give it the least role it needs: `admin` to manage scopes, connections or secrets, or only plan them (a plan reads the config), and to rename or delete workspaces; to make workspaces, an `admin` credential for every workspace in the org. Then:

```sh
export OC_API_TOKEN=occ_…
```

```terraform
# The credential and the endpoint come from the environment:
#   OC_API_TOKEN=occ_…   a machine credential
#   OC_API_URL=…         only to point somewhere other than the hosted API
provider "openconduit" {}
```

In GitHub Actions you need no secret: make a **CI trust** on the same page, which says which repository and branch or environment may have a credential, with which role. Then give the job `permissions: id-token: write` and the trust's id, which isn't a secret:

```yaml
permissions:
  contents: read
  id-token: write
env:
  OC_OIDC_TRUST: 0b1c2d3e-…
```

The provider trades the job's identity for a credential that lasts minutes, and for another when a long apply outlives it.

| Setting | Environment | Default |
| --- | --- | --- |
| `token` | `OC_API_TOKEN` | none: this or `oidc_trust` is required |
| `oidc_trust` | `OC_OIDC_TRUST` | none; `OC_API_TOKEN` wins if both are in the environment |
| `endpoint` | `OC_API_URL` | `https://api.app.openconduit.net` |
| `max_retries` | `OC_API_MAX_RETRIES` | 8 |

Prefer the environment to writing the token in configuration. The token is sent only as a bearer header, only over https (plain http is refused except to a loopback address), and is masked in the provider's logs. It is never in state.

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `endpoint` (String) The API's base URL. Defaults to `$OC_API_URL`, then `https://api.app.openconduit.net`. Must be https, except to a loopback address.
- `max_retries` (Number) How many times a call the API says to retry (429, 502, 503, 504, or no answer) is tried again. Defaults to `$OC_API_MAX_RETRIES`, then 8.
- `oidc_trust` (String) In GitHub Actions, a CI trust's id: the job's own identity is traded for a credential that lasts minutes, so it needs no token. Defaults to `$OC_OIDC_TRUST`, used when there's no token. The job needs `permissions: id-token: write`.
- `token` (String, Sensitive) A machine credential (`occ_…`), issued by an owner or admin of the org. Prefer `$OC_API_TOKEN` to writing it here.

## What Terraform owns

A workspace's config is one document, shared by the platform, the dashboard and Terraform. The provider never owns the whole document:

- **The dashboard's steps** each have a resource: `openconduit_claude_code`, `openconduit_github_repository`, `openconduit_github`, `openconduit_slack` and `openconduit_email`. They do what the dashboard's page does, so the agents they set up are ours, and we keep them up to date: a release changes nothing in your plan. A step that's been taken already is taken over, with no import. A setting you leave out stays as it is, and is never a change in the plan.
- **Open Work.** Where the dashboard would ask before cancelling Work, a change or destroy is refused and says what it would cancel. Set `force = true` on the resource and apply to agree.
- **Platform settings** (the secret store, backups, webhooks, limits) are the platform's. Terraform never writes them.
- **Agents of your own.** An `openconduit_scope` holds what you chose, and nothing of how the platform runs it. A release that changes that, such as the runner's image, changes nothing in your plan. The plan checks it against the workspace: a model, an operation, a repository, a channel or an agent that isn't there fails on its own attribute. A scope with `definition` is raw config instead, yours to keep up to date.
- **Each `openconduit_scope` and `openconduit_connection` owns one element** of the document, by its id. A change reads the running config, changes only that element, and applies it over the generation it read (`If-Match`). If someone applied in between, it reads again and reapplies, keeping their change.
- **Scopes and connections Terraform didn't make are left alone**, including those the dashboard and the resources above make. Making one that already exists is refused: import it to manage it.
- **Drift.** A change made in the dashboard to something Terraform owns shows in the next plan, and apply puts Terraform's definition back. One that removes it shows as a create. To let the dashboard own something again, drop it from configuration with a `removed` block (`lifecycle { destroy = false }`).
- **Consent** (installing the GitHub App, adding to Slack) is a person's to give, in the dashboard, and stays when you destroy the rest: only destroying the workspace lets go of them. The credential may add the repositories that whoever connected the App can push to on GitHub.
- **Secrets are write-only.** A value goes from configuration to the workspace's store once, and is never in the plan, the state or a log; the API never returns it. Terraform therefore can't see a value changed elsewhere: bump `value_wo_version` to send yours again. Like scopes, a secret that already exists (one the dashboard set, say) is never overwritten: import it to manage it. Reference secrets from definitions by their `reference` (or `stored:<name>`), never inline a value.
- **Workspaces.** Sign-up makes an org's first workspace, and an org may have one by default. An `openconduit_workspace` with its `slug` or its `name` takes it over, and the plan says so. To leave it alone, read it with the data source of the same name. Destroying a managed workspace destroys its cell and everything in it, so `deletion_protection` is on by default.

## Behaviour

- **Ids** are stable: a workspace's UUID; `<workspace_id>/<scope_id>`, `<workspace_id>/<connection_id>`, `<workspace_id>/<name>` and `<workspace_id>/<owner>/<repository>` for what there can be many of; the workspace's own id for the rest. Every resource can be imported, a workspace by id or slug.
- **Retries** are bounded: 429, 502, 503 and 504 (waiting `Retry-After`, at most 30 s) and requests that got no answer, at most `max_retries` times. A workspace that's asleep or restarting is waited for, up to 10 minutes: some changes restart it. Refusals (400, 401, 403, 404, 409, 412, 422) are not retried; each error carries the API's stable code and the request id, which is in the org's audit trail.
- **Creating a workspace** sends one `Idempotency-Key` for all its retries, so a retried create never makes two. It is saved to state as soon as it exists, then waits until `ready` (`timeouts.create`, 30 minutes by default); one that fails or doesn't get ready in time is tainted, never lost.
- **Deleting a workspace** waits until it's gone (`timeouts.delete`). Its subscription, if it has one, ends at once: metered use is billed, and the rest of the period isn't refunded.
- **Another org's credential.** The API answers 404 alike for "deleted" and "not yours". So that a wrong credential never makes Terraform plan to recreate everything, a 404 counts as deleted only when the credential belongs to the org the resource was made or imported under; otherwise the plan stops with an error.
