---
page_title: "openconduit_scope Resource - Open Conduit Cloud"
subcategory: ""
description: |-
  Agents of your own in a workspace: what starts them, what they do and what they may do. And scripts that look whether one is needed.
---

# openconduit_scope (Resource)

Agents of your own in a workspace: what starts them, what they do and what they may do. And scripts, which look whether an agent is needed. Say only that. How they run, sign in and connect is the platform's, which keeps it up to date, so it's never in a plan.

A model, an operation, a repository, a channel or an agent that doesn't exist fails the plan, and the error says where it is. A change somebody made in the dashboard shows in the plan on the attribute it's about, and applying puts yours back.

For what this can't say, write the scope whole in `definition` instead.

A scope that's there already is refused: import it instead (`<workspace_id>/<scope_id>`).

## Examples

These go in one workspace, beside its other resources. [The provider's page](../index.md#an-agent-of-your-own) has a whole `main.tf`.

### Pull requests

```terraform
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

### Issues

```terraform
# Sorts each issue somebody labels "triage".
resource "openconduit_scope" "triage" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "triage"
  name         = "Triage"

  agents = {
    sorter = {
      model        = "claude-haiku-5-5"
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["comment"] }]
      instructions = "Say in a comment which part of the code the issue is about, and what's missing from it."
    }
  }

  triggers = [
    { agent = "sorter", issues = { labels = ["triage"] } },
  ]
}
```

### Slack

```terraform
# Answers in #help, and has the agent of another scope do the code work.
resource "openconduit_scope" "help" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "help"
  name         = "Help"

  agents = {
    answers = {
      repositories = [{ repository = openconduit_github_repository.web.repository }]
      instructions = "Answer the question, from the code. Hand over anything that needs a change."
      hands_to     = ["${openconduit_scope.upgrades.scope_id}/fixer"]
    }
  }

  triggers = [
    { agent = "answers", slack = { channel = "#help" } },
  ]
}
```

The agent it hands work to is the one above, which works with its own access: this one can't push, and still can't after handing over.

### A Slack channel shared with a customer

People from another Slack workspace can start this one, in its channel and no other:

```terraform
# Answers customers in #acme-support, a channel shared with their Slack.
resource "openconduit_scope" "support" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "support"
  name         = "Support"

  agents = {
    support = {
      instructions = "Answer the customer's question about our product. If you don't know, say that someone will reply."
    }
  }

  triggers = [
    { agent = "support", slack = { channel = "#acme-support", every_message = true, listen_to_external = true } },
  ]
}
```

### A schedule

```terraform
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
```

### A script that looks first

Every other trigger starts an agent, and each run of one uses a model. Here a script looks, and starts the agent only when it finds something:

```terraform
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
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push", "open_pull_requests"] }]
      instructions = "Find out why the certificate didn't renew, and open a pull request that fixes it."
    }
  }

  triggers = [
    { script = "expiry", schedule = { cron = "7 * * * *" } },
  ]
}
```

`check-expiry.sh` calls the agent with `call-agent`, and what it says is the agent's task:

```shell
set -e
cert=$(openssl s_client -connect ${host}:443 -servername ${host} </dev/null | openssl x509)

if ! echo "$cert" | openssl x509 -noout -checkend $((14 * 24 * 60 * 60)); then
  call-agent "The certificate of ${host} is about to expire: $(echo "$cert" | openssl x509 -noout -enddate)"
fi
```

- **A run that finds nothing** uses no model. It costs its runner's time, about half a minute with the start, and the smallest runner counts a quarter: about 90 of a month's runner-minutes for one an hour.
- **A script that fails** starts no agent, whatever it called, and shows with the other failures on **Home**. It still runs the next time something starts it.
- **It doesn't nag.** While the agent's Work is open, the script starts no other. After that it's a day from one call to the next, or `again_after_minutes`.
- **For several things, each with an agent of its own,** say which: `call-agent --about "$host" "It expires soon."`

### An AWS alarm

```terraform
# Looks into a CloudWatch alarm in the code, and opens a pull request.
resource "openconduit_scope" "alarms" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "alarms"
  name         = "Alarms"

  agents = {
    investigator = {
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push", "open_pull_requests"] }]
      instructions = "Find what in the code set the alarm off. Open a pull request that fixes it."
    }
  }

  triggers = [{ agent = "investigator", aws_sns = {} }]
}

# Subscribe the alarms' SNS topic to it, over HTTPS.
output "alarms_url" {
  value     = openconduit_scope.alarms.aws_sns_url
  sensitive = true
}
```

To subscribe the topic in the same configuration:

```terraform
resource "aws_sns_topic_subscription" "alarms" {
  topic_arn              = aws_sns_topic.alarms.arn
  protocol               = "https"
  endpoint               = openconduit_scope.alarms.aws_sns_url
  endpoint_auto_confirms = true
}
```

### Email

```terraform
# Answers what customers forward to the workspace's address.
resource "openconduit_scope" "inbox" {
  workspace_id = openconduit_email.acme.workspace_id
  scope_id     = "inbox"
  name         = "Inbox"

  agents = {
    replies = { instructions = file("${path.module}/inbox.md") }
  }

  triggers = [{ agent = "replies", email = {} }]
}
```

### A webhook

```terraform
# Checks each deploy another service tells it of, and publishes a package.
resource "openconduit_scope" "deploys" {
  workspace_id = openconduit_workspace.acme.id
  scope_id     = "deploys"
  name         = "Deploys"

  agents = {
    checker = {
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push"] }]
      playbook     = "docs/agents/deploys.md" # in the repository
      secrets      = { NPM_TOKEN = openconduit_secret.npm.name }
      hosts        = ["registry.npmjs.org"]
      runner       = { cpu = 2, memory_gb = 8 }
    }
  }

  triggers = [{
    agent = "checker"
    webhook = {
      name         = "deploys"
      delivery_key = "header:X-Delivery"
      signature    = { secret = openconduit_secret.deploys.name, header = "X-Signature" }
    }
  }]

  at_once = 1
  budgets = [{ max = 20, period = "week" }]
}

# Where the service sends to.
output "deploys_url" {
  value     = openconduit_scope.deploys.webhook_urls["deploys"]
  sensitive = true
}
```

### By hand, or from a pipeline

Every agent can be started this way too, whatever its triggers. With [`oc-cloud`](https://www.npmjs.com/package/@open-conduit/oc-cloud):

```sh
oc-cloud work run --scope upgrades --kind ci.task --binding fixer \
  --title "Update the lockfile" --body "Update the lockfile, and push it to a branch."
```

### The whole scope, as JSON

For what the attributes can't say. Yours to keep up to date, and a release doesn't change it. For an agent on a runner, write `platform` as its `image`: it gets the runner image of the day.

```terraform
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
```

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `scope_id` (String) The scope's ID: lower-case letters, digits, `-` and `_`. Changing it replaces the scope.
- `workspace_id` (String) The workspace's id. Changing it undoes this in the one and does it in the other.

### Optional

- `agents` (Attributes Map) The scope's agents, by name. (see [below for nested schema](#nestedatt--agents))
- `at_once` (Number) How many of its agents run at once. Left out, as many as the workspace's plan allows.
- `budgets` (Attributes List) What it may spend. Work over a budget waits. (see [below for nested schema](#nestedatt--budgets))
- `can_file_issues_in` (Set of String) Other scopes whose repositories its agents may open issues and comment in, by ID. The agent needs each of those in its `repositories` too, with `open_issues` or `comment`.
- `can_read` (Set of String) Other scopes whose Work its agents may follow, by ID. For one's issues and pull requests, the agent needs the repository in its `repositories` too.
- `definition` (String) Instead of all the above: the whole scope as a JSON object (use `jsonencode`), without its `id`. It's what the daemon's own config has for a scope, such as `bindings`, `routes`, `extensions`, `authorization` and `secret_refs`. Name secrets (`stored:<name>`), never their values. For our own runner image, write `platform` as a runner's `image`: each release brings the new one.
- `force` (Boolean) Whether changing or destroying the scope may cancel its Work that's still open. Until it's true, a change that would is refused, and says what it would take. Before a destroy, set it and apply first.
- `name` (String) What people see the scope as.
- `scripts` (Attributes Map) The scope's scripts, by name. A trigger can start one instead of an agent, to look first whether an agent is needed. A run that finds nothing uses no model, only its runner's time: on the smallest, a quarter of a runner-minute for each minute. (see [below for nested schema](#nestedatt--scripts))
- `triggers` (Attributes List) What starts them, each with one thing beside its `agent` or `script`. The first that matches takes it. Anyone who may start Work can also start an agent by hand or with the API, so a scope needs none. (see [below for nested schema](#nestedatt--triggers))

### Read-Only

- `aws_sns_url` (String, Sensitive) With an `aws_sns` trigger: the HTTPS endpoint to subscribe the topic to. Whoever has it can start the agent.
- `changed_elsewhere` (List of String) What somebody changed in the workspace that no attribute here is about, by where it is in the scope's config. Applying puts it back.
- `id` (String) `<workspace_id>/<scope_id>`.
- `webhook_urls` (Map of String, Sensitive) Each webhook's URL, by the webhook's name. Whoever has one can start the agent, unless the webhook checks a signature.

<a id="nestedatt--agents"></a>
### Nested Schema for `agents`

Optional:

- `executor` (String) What it runs on. `claude-code` and `codex` are coding agents, each on a runner of its own. `chat` answers at once and uses no runner, but has no shell and no files. Left out, it's Claude Code, or Codex if that's the only account the workspace has.
- `hands_to` (Set of String) The agents it may hand work to, and hear back from: one of this scope's by name, or another scope's as `scope/agent`. The other one works with its own access, and gives none of it away.
- `hosts` (Set of String) Hosts it uses besides its model's and GitHub's, declared on its runner. Runners reach any public address today, whether it's listed or not.
- `instructions` (String) What it does, in your words: a string, or `file("…")`. `{number}` in it is the issue's or pull request's number.
- `may` (Set of String) What it may do that isn't in a repository: `ask_people` (it asks your team in the dashboard, and waits), or a single operation of another service's. What it may do in a repository goes with that one, in `repositories`. It has nothing you don't name, but for reading its repositories and answering where it was asked.
- `model` (String) The model, such as `claude-opus-5-6`, or one of OpenRouter's, such as `openai/gpt-6-luna`. Left out, it's Claude Sonnet 5.5, or Codex's own choice.
- `playbook` (String) Instead of `instructions`: a file of them in the first of its `repositories`, such as `docs/agents/upgrades.md`, or `work-issue`, which works an issue until its pull request is merged.
- `posts_in` (Set of String) The Slack channels it may post in, by name (`#ops`) or ID. It can always answer in a thread that started it.
- `repositories` (Attributes List) The repositories it may use, each with what it may do there. It can use no others, and no other agent has anything by this. It may read the code of each. It works in the first one: with `clone` or `push` there, it starts in a clone of it, and its triggers watch that one unless they name another. (see [below for nested schema](#nestedatt--agents--repositories))
- `repository` (String) Until 0.6, the one repository it worked in. Write `repositories` instead: this is refused.
- `runner` (Attributes) Its runner's size. Left out, it's 1 vCPU and 8 GB with a clone, else 0.5 and 1. A plan with smaller runners gives it the plan's. (see [below for nested schema](#nestedatt--agents--runner))
- `secrets` (Map of String) Variables its commands see, each with the name of the workspace's secret that has its value: `{ NPM_TOKEN = openconduit_secret.npm.name }`.
- `timeout_minutes` (Number) How long one turn may take. Left out, an hour.
- `tools` (Set of String) The MCP servers whose tools it has, by name. Add a server in the dashboard, under **MCP servers**.

<a id="nestedatt--agents--repositories"></a>
### Nested Schema for `agents.repositories`

Required:

- `repository` (String) The repository, as `owner/name`: one of the workspace's.

Optional:

- `may` (Set of String) What it may do there besides read. Each is a group: `comment`, `open_issues`, `close_issues`, `clone`, `push`, `open_pull_requests`, `review` or `merge`. Or a single operation, such as `github.pr.update-branch`. `clone` is for a repository it searches and doesn't change: it can clone it, and GitHub refuses a push. `push` is a clone it can push from. With neither, it reads a file or runs a search at a time, with no clone to wait for.


<a id="nestedatt--agents--runner"></a>
### Nested Schema for `agents.runner`

Optional:

- `cpu` (Number) vCPUs.
- `memory_gb` (Number) Memory, in GB.



<a id="nestedatt--budgets"></a>
### Nested Schema for `budgets`

Required:

- `max` (Number) The most it may spend.

Optional:

- `per` (String) What each budget is for: the whole `scope`, each piece of `work` or each `person` who asks. Left out, the scope.
- `period` (String) How often it starts again: every `day`, `week` or `month`. Left out, it never does.
- `unit` (String) What it's counted in. Left out, `usd`.


<a id="nestedatt--scripts"></a>
### Nested Schema for `scripts`

Required:

- `run` (String) The script: a string, or `file("…")`. It's for `sh`, unless its first line names another with `#!`. With a `repository` it runs in a clone, so it can be a file there, such as `./scripts/check.sh`. What started it is in the file `$OC_EVENT_FILE`: for a webhook, just what was posted.

Optional:

- `again_after_minutes` (Number) How long after one call the script may start its agent again. Left out, a day. While the agent's Work from the last call is open, it never does. Each of several things can have an agent of its own, and a time of its own, with `call-agent --about "the thing" "what it found"`.
- `calls` (String) The agent it may start: one of this scope's by name, or another scope's as `scope/agent`. The script starts it with `call-agent "what it found"`, and that is the agent's task. The agent starts once the script has ended with status 0. Any other status is a failure, and starts nothing.
- `hosts` (Set of String) Hosts it uses, declared on its runner. Runners reach any public address today, whether it's listed or not.
- `repository` (String) The repository it has a clone of, as `owner/name`: one of the workspace's. Git is signed in there, and may push.
- `runner` (Attributes) Its runner's size. Left out, it's the smallest, 0.25 vCPU and 0.5 GB, or 1 GB with a clone. (see [below for nested schema](#nestedatt--scripts--runner))
- `secrets` (Map of String) Variables it sees, each with the name of the workspace's secret that has its value: `{ API_TOKEN = openconduit_secret.api.name }`.
- `timeout_minutes` (Number) How long it may run. Left out, ten minutes.

<a id="nestedatt--scripts--runner"></a>
### Nested Schema for `scripts.runner`

Optional:

- `cpu` (Number) vCPUs.
- `memory_gb` (Number) Memory, in GB.



<a id="nestedatt--triggers"></a>
### Nested Schema for `triggers`

Optional:

- `agent` (String) The agent it starts.
- `aws_sns` (Attributes) What an SNS topic sends to `aws_sns_url`. (see [below for nested schema](#nestedatt--triggers--aws_sns))
- `email` (Attributes) An email to the workspace's address. Turn Email on first (`openconduit_email`). (see [below for nested schema](#nestedatt--triggers--email))
- `issues` (Attributes) A GitHub issue that's open. Without `labels` it's every one, those open already included. (see [below for nested schema](#nestedatt--triggers--issues))
- `pull_requests` (Attributes) A GitHub pull request that's open. (see [below for nested schema](#nestedatt--triggers--pull_requests))
- `schedule` (Attributes) Set times. (see [below for nested schema](#nestedatt--triggers--schedule))
- `script` (String) Or the script it starts, which may then start an agent.
- `slack` (Attributes) A mention of the app in a Slack channel it's in. The workspace's own Slack agent leaves that channel to this one. (see [below for nested schema](#nestedatt--triggers--slack))
- `webhook` (Attributes) A POST from another service to the webhook's own URL, which `webhook_urls` has. (see [below for nested schema](#nestedatt--triggers--webhook))

<a id="nestedatt--triggers--aws_sns"></a>
### Nested Schema for `triggers.aws_sns`

Optional:

- `alarms` (Boolean) Whether a CloudWatch alarm that fires starts it. Left out, it does.
- `notifications` (Boolean) Whether anything else the topic sends does. Left out, it doesn't.


<a id="nestedatt--triggers--email"></a>
### Nested Schema for `triggers.email`

Optional:

- `addresses` (Set of String) Only what's sent to these addresses: the workspace's own, or ones that forward to it.


<a id="nestedatt--triggers--issues"></a>
### Nested Schema for `triggers.issues`

Optional:

- `authors` (Set of String) Only issues by these people or bots, by GitHub login. Left out, it's your team's.
- `labels` (Set of String) Only an issue with any of these labels.
- `repository` (String) The repository, if it isn't the agent's first or the script's. An agent has to have it in its `repositories`.


<a id="nestedatt--triggers--pull_requests"></a>
### Nested Schema for `triggers.pull_requests`

Optional:

- `authors` (Set of String) Only pull requests by these people or bots, by GitHub login, such as `dependabot[bot]`. Left out, it's your team's.
- `drafts` (Boolean) Whether a draft starts it. Left out, a draft waits until it's ready for review.
- `repository` (String) The repository, if it isn't the agent's first or the script's. An agent has to have it in its `repositories`.


<a id="nestedatt--triggers--schedule"></a>
### Nested Schema for `triggers.schedule`

Required:

- `cron` (String) The times, as five cron fields: `0 9 * * 1-5` is every weekday at nine.

Optional:

- `time_zone` (String) The time zone they're in, such as `Europe/London`. Left out, UTC.


<a id="nestedatt--triggers--slack"></a>
### Nested Schema for `triggers.slack`

Required:

- `channel` (String) The channel, by name (`#help`) or ID.

Optional:

- `every_message` (Boolean) Whether every message there starts it, and not only a mention.
- `listen_to_external` (Boolean) Whether people from other Slack workspaces can start it too, in a channel you share with them. They can then ask for anything it may do. Left out, they can't, whatever `openconduit_slack` says: that's for the workspace's own Slack agent.


<a id="nestedatt--triggers--webhook"></a>
### Nested Schema for `triggers.webhook`

Required:

- `name` (String) Its name, which is in its URL.

Optional:

- `correlation_key` (String) Where a request says what it's about, so that the next about the same reaches the same agent: `header:NAME` or `body:/pointer`.
- `delivery_key` (String) Where a request says which it is, so that one sent twice counts once: `header:X-Delivery` or `body:/id`.
- `signature` (Attributes) How to check a request's signature, an HMAC-SHA256 of its body. (see [below for nested schema](#nestedatt--triggers--webhook--signature))

<a id="nestedatt--triggers--webhook--signature"></a>
### Nested Schema for `triggers.webhook.signature`

Required:

- `header` (String) The header the signature is in.
- `secret` (String) The name of the workspace's secret that signs it.

Optional:

- `prefix` (String) What comes before it there, such as `sha256=`.

## Import

```shell
# <workspace_id>/<scope_id>
terraform import openconduit_scope.platform 6f1c1f9e-8d0a-4a51-9b1c-2a5d7c1e0f00/platform
```

A scope made elsewhere in the short form comes back as attributes. Any other comes back as `definition`.
