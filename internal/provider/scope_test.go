package provider

// Scopes, against fakeAPI. acceptance_scopes_test.go does it against a real
// control plane and cell.

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func scopeConfig(f *fakeAPI, ws *fakeWorkspace, more string) string {
	return providerBlock(f, tokenA) + fmt.Sprintf(`
locals { ws = %q }
resource "openconduit_github_repository" "web" {
  workspace_id = local.ws
  repository   = "acme/web"
}
`, ws.ID) + more
}

const upgradesScope = `
resource "openconduit_scope" "upgrades" {
  workspace_id = local.ws
  scope_id     = "upgrades"
  name         = "Upgrades"
  agents = {
    fixer = {
      repositories = [{ repository = openconduit_github_repository.web.repository, may = ["push", "comment"] }]
      instructions = "Make the checks pass."
    }
  }
  triggers = [{ agent = "fixer", pull_requests = { authors = ["dependabot[bot]"] } }]
}
`

// everythingScope has each attribute there is, so each goes there and back.
const everythingScope = `
resource "openconduit_github_repository" "api" {
  workspace_id = local.ws
  repository   = "acme/api"
}
resource "openconduit_github_repository" "docs" {
  workspace_id = local.ws
  repository   = "acme/docs"
}
resource "openconduit_scope" "everything" {
  workspace_id = local.ws
  scope_id     = "everything"
  name         = "Everything"
  agents = {
    coder = {
      executor        = "claude-code"
      model           = "claude-opus-5-6"
      playbook        = "docs/coder.md"
      repositories = [
        { repository = openconduit_github_repository.web.repository, may = ["push", "comment"] },
        { repository = openconduit_github_repository.api.repository, may = ["clone"] },
        { repository = openconduit_github_repository.docs.repository },
      ]
      runner          = { cpu = 0.5, memory_gb = 4 }
      hosts           = ["registry.example.com"]
      timeout_minutes = 30
      secrets         = { NPM_TOKEN = "npm" }
      tools           = ["docs"]
      may             = ["ask_people"]
      posts_in        = ["#ops"]
      hands_to        = ["${openconduit_scope.upgrades.scope_id}/fixer"]
    }
  }
  scripts = {
    checks = {
      run                 = "./scripts/check.sh"
      calls               = "coder"
      again_after_minutes = 90
      repository          = openconduit_github_repository.web.repository
      runner              = { cpu = 0.25 }
      hosts               = ["status.example.com"]
      timeout_minutes     = 3
      secrets             = { API_TOKEN = "api" }
    }
  }
  triggers = [
    { script = "checks", schedule = { cron = "7 * * * *" } },
    { agent = "coder", issues = { repository = "acme/web", labels = ["b", "a"], authors = ["ada"] } },
    { agent = "coder", pull_requests = { drafts = true } },
    { agent = "coder", slack = { channel = "#help", every_message = true, listen_to_external = true } },
    { agent = "coder", schedule = { cron = "0 9 * * 1-5", time_zone = "Europe/London" } },
    { agent = "coder", email = {} },
    { agent = "coder", aws_sns = { notifications = true } },
    { agent = "coder", webhook = {
      name            = "deploys"
      delivery_key    = "header:X-Id"
      correlation_key = "body:/id"
      signature       = { secret = "hook", header = "X-Signature", prefix = "sha256=" }
    } },
  ]
  at_once            = 2
  budgets            = [{ max = 20.5, period = "week" }, { max = 2, unit = "usd", per = "work" }]
  can_read           = [openconduit_scope.upgrades.scope_id]
  can_file_issues_in = [openconduit_scope.upgrades.scope_id]
}
`

func scopesWorkspace(f *fakeAPI) *fakeWorkspace {
	ws := f.seed(orgA, "acme", "Acme")
	ws.account, ws.team = "acme", "Acme"
	return ws
}

func TestAScopeInTheShortForm(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := scopesWorkspace(f)
	both := scopeConfig(f, ws, upgradesScope+everythingScope)
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: both, Check: resource.ComposeTestCheckFunc(
			resource.TestCheckResourceAttr("openconduit_scope.everything", "aws_sns_url", "https://hooks.example.test/sns/everything"),
			resource.TestCheckResourceAttr("openconduit_scope.everything", "webhook_urls.deploys", "https://hooks.example.test/webhook/everything/deploys"),
			resource.TestCheckResourceAttr("openconduit_scope.everything", "changed_elsewhere.#", "0"),
			resource.TestCheckNoResourceAttr("openconduit_scope.upgrades", "aws_sns_url"),
			func(*terraform.State) error {
				got, _ := json.Marshal(ws.short["everything"].spec)
				want := `{"agents":{"coder":{"executor":"claude-code","handsTo":["upgrades/fixer"],"hosts":["registry.example.com"],"may":["ask_people"],` +
					`"model":"claude-opus-5-6","playbook":"docs/coder.md","postsIn":["#ops"],"repositories":[{"may":["comment","push"],"repository":"acme/web"},{"may":["clone"],"repository":"acme/api"},{"repository":"acme/docs"}],"runner":{"cpu":0.5,"memoryGb":4},"secrets":{"NPM_TOKEN":"npm"},"timeoutMinutes":30,"tools":["docs"]}},` +
					`"atOnce":2,"budgets":[{"max":20.5,"period":"week"},{"max":2,"per":"work","unit":"usd"}],"canFileIssuesIn":["upgrades"],"canRead":["upgrades"],"name":"Everything",` +
					`"scripts":{"checks":{"againAfterMinutes":90,"calls":"coder","hosts":["status.example.com"],"repository":"acme/web","run":"./scripts/check.sh","runner":{"cpu":0.25},"secrets":{"API_TOKEN":"api"},"timeoutMinutes":3}},` +
					`"triggers":[{"schedule":{"cron":"7 * * * *"},"script":"checks"},{"agent":"coder","issues":{"authors":["ada"],"labels":["a","b"],"repository":"acme/web"}},{"agent":"coder","pullRequests":{"drafts":true}},` +
					`{"agent":"coder","slack":{"channel":"#help","everyMessage":true,"listenToExternal":true}},{"agent":"coder","schedule":{"cron":"0 9 * * 1-5","timeZone":"Europe/London"}},{"agent":"coder","email":{}},` +
					`{"agent":"coder","awsSns":{"notifications":true}},{"agent":"coder","webhook":{"correlationKey":"body:/id","deliveryKey":"header:X-Id","name":"deploys","signature":{"header":"X-Signature","prefix":"sha256=","secret":"hook"}}}]}`
				if string(got) != want {
					return fmt.Errorf("the API was given\n%s\nwant\n%s", got, want)
				}
				return nil
			},
		)},
		resource.TestStep{Config: both, ConfigPlanChecks: noChanges},
		// Somebody changes the agent's model, takes a trigger out and adds
		// what the short form has no word for: each shows, and is put back.
		resource.TestStep{
			PreConfig: func() {
				one := ws.short["upgrades"]
				one.spec["agents"].(map[string]any)["fixer"].(map[string]any)["model"] = "claude-haiku-5-5"
				one.spec["triggers"] = []any{}
				one.changed = []string{"bindings/fixer/config/env"}
			},
			Config: both,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("openconduit_scope.upgrades", plancheck.ResourceActionUpdate),
				plancheck.ExpectResourceAction("openconduit_scope.everything", plancheck.ResourceActionNoop),
				differsAt("openconduit_scope.upgrades", "agents", "triggers", "changed_elsewhere"),
			}},
			Check: func(*terraform.State) error {
				if one := ws.short["upgrades"]; len(one.changed) > 0 || len(one.spec["triggers"].([]any)) != 1 {
					return fmt.Errorf("not put back: %v", one)
				}
				return nil
			},
		},
		resource.TestStep{ResourceName: "openconduit_scope.everything", ImportState: true, ImportStateId: ws.ID + "/everything", ImportStateVerify: true},
		// One goes and the other stays as it is.
		resource.TestStep{Config: scopeConfig(f, ws, upgradesScope), Check: func(*terraform.State) error {
			if ws.short["everything"] != nil || ws.short["upgrades"] == nil {
				return fmt.Errorf("the wrong scope went: %v", ws.short)
			}
			return nil
		}},
		// Deleted in the dashboard, it's made again.
		resource.TestStep{PreConfig: func() { delete(ws.short, "upgrades") }, Config: scopeConfig(f, ws, upgradesScope),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("openconduit_scope.upgrades", plancheck.ResourceActionCreate)}}},
	))
}

func TestAPlanSaysWhatIsWrongWithAScope(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := scopesWorkspace(f)
	ws.team = ""
	scope := func(agent, triggers string) string {
		return scopeConfig(f, ws, fmt.Sprintf(`
resource "openconduit_scope" "bad" {
  workspace_id = local.ws
  scope_id     = "bad"
  name         = "Bad"
  agents       = { fixer = %s }
  triggers     = %s
}
`, agent, triggers))
	}
	on := `[{ agent = "fixer", schedule = { cron = "0 9 * * *" } }]`
	looks := func(calls, triggers string) string {
		return strings.Replace(scope(`{}`, triggers), "  triggers ", `  scripts = {
    fine = { run = "true" }
    look = {
      run   = "true"
      calls = "`+calls+`"
    }
  }
  triggers `, 1)
	}
	// Each plan fails, with what's wrong and the line it's on.
	bad := func(agent, triggers, says string) resource.TestStep {
		return resource.TestStep{Config: scope(agent, triggers), PlanOnly: true, ExpectError: words(says)}
	}
	resource.UnitTest(t, stepsCase(f,
		bad(`{ model = "claude-sonet-5-5" }`, on, "Did you mean `claude-sonnet-5-5`?"),
		bad(`{ repositories = [{ repository = "acme/web", may = ["pushing"] }] }`, on, "`pushing` isn't something an agent may do"),
		bad(`{ may = ["push"] }`, on, "`push` is something it may do in a repository"),
		bad(`{ repositories = [{ repository = "acme/web" }, { repository = "acme/wbe" }] }`, on, "doesn't have the repository acme/wbe"),
		bad(`{ hands_to = ["upgrades/fixer"] }`, on, "has no scope upgrades"),
		bad(`{}`, `[{ agent = "fixr", schedule = { cron = "0 9 * * *" } }]`, "has no such agent"),
		bad(`{}`, `[{ agent = "fixer" }]`, "This has 0: write one trigger for each"),
		bad(`{}`, `[{ agent = "fixer", email = {}, aws_sns = {} }]`, "This has 2: write one trigger for each"),
		bad(`{ repositories = [{ repository = "web" }] }`, on, "must be owner/name"),
		// As 0.5 had it, with its value known or not.
		bad(`{ repository = "acme/web" }`, on, `agents["fixer"].repository`),
		bad(`{ repository = openconduit_github_repository.web.id, may = ["push"] }`, on, "Write `repositories` instead"),
		resource.TestStep{PlanOnly: true, Config: looks("fixr", `[{ script = "look", schedule = { cron = "0 9 * * *" } }]`),
			ExpectError: regexp.MustCompile("(?s)[0-9]+: +look = \\{.*This scope has no agent `fixr`\\..*scripts\\[\"look\"\\]\\.calls")},
		resource.TestStep{PlanOnly: true, Config: looks("fixer", `[{ script = "look", agent = "fixer", schedule = { cron = "0 9 * * *" } }]`),
			ExpectError: words("Give it an agent or a script to start")},
		bad(`{}`, `[{ schedule = { cron = "0 9 * * *" } }]`, "Give it an agent or a script to start"),
		// What isn't known yet doesn't hide what's wrong elsewhere, and isn't
		// itself taken for missing.
		resource.TestStep{PlanOnly: true, ExpectError: words("Did you mean `claude-sonnet-5-5`?"), Config: scope(`{ model = "claude-sonet-5-5", instructions = terraform_data.later.id }`, on) + `
resource "terraform_data" "later" {}
`},
		resource.TestStep{PlanOnly: true, ExpectNonEmptyPlan: true, Config: scope(`{ repositories = [{ repository = terraform_data.later.id, may = ["push"] }] }`, `[{ agent = "fixer", pull_requests = {} }]`) + `
resource "terraform_data" "later" {}
`},
		resource.TestStep{PlanOnly: true, ExpectNonEmptyPlan: true, Config: scope(`{ repositories = [for r in terraform_data.later[*].id : { repository = r }] }`, `[{ agent = "fixer", pull_requests = {} }]`) + `
resource "terraform_data" "later" {}
`},
		resource.TestStep{PlanOnly: true, ExpectNonEmptyPlan: true, Config: scope(`{ repositories = terraform_data.later.output }`, `[{ agent = "fixer", pull_requests = {} }]`) + `
resource "terraform_data" "later" { input = [{ repository = uuid(), may = ["push"] }] }
`},
		// Slack isn't connected: the plan is good, and applying says what to do.
		resource.TestStep{Config: scope(`{}`, `[{ agent = "fixer", slack = { channel = "#help" } }]`),
			ExpectError: words("Slack isn't connected to this workspace yet. (request")},
	))
}

func TestAScopeWithOpenWork(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := scopesWorkspace(f)
	forced := func(force bool) string {
		return scopeConfig(f, ws, fmt.Sprintf(`
resource "openconduit_scope" "one" {
  workspace_id = local.ws
  scope_id     = "one"
  name         = "One"
  agents       = { %s = {} }
  force        = %t
}
`, map[bool]string{false: "a", true: "b"}[force], force))
	}
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: forced(false)},
		resource.TestStep{PreConfig: func() { ws.short["one"].open = 1 }, Config: scopeConfig(f, ws, ""), ExpectError: words("set force = true, apply, and then destroy")},
		resource.TestStep{Config: forced(true)},
		resource.TestStep{PreConfig: func() { ws.short["one"].open = 1 }, Config: scopeConfig(f, ws, "")},
	))
}

func TestAScopeWrittenWhole(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := scopesWorkspace(f)
	raw := func(executor string) string {
		return scopeConfig(f, ws, fmt.Sprintf(`
resource "openconduit_scope" "upgrades" {
  workspace_id = local.ws
  scope_id     = "upgrades"
  definition   = jsonencode({ name = "Raw", bindings = [{ name = "a", executor = %q, container = { provider = "runner", config = { image = "platform" } } }] })
}
`, executor))
	}
	gone := func(*terraform.State) error {
		if hasScope(ws.config, "upgrades") {
			return fmt.Errorf("the whole one is still there")
		}
		return nil
	}
	replaced := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction("openconduit_scope.upgrades", plancheck.ResourceActionDestroyBeforeCreate)}}
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: scopeConfig(f, ws, `
resource "openconduit_scope" "both" {
  workspace_id = local.ws
  scope_id     = "both"
  name         = "Both"
  definition   = "{}"
}
`), ExpectError: words("definition is the whole scope")},
		resource.TestStep{Config: raw("wrong"), PlanOnly: true, ExpectError: words("bindings/0/executor: no executor is called wrong")},
		resource.TestStep{Config: raw("claude-code")},
		resource.TestStep{Config: raw("claude-code"), ConfigPlanChecks: noChanges},
		resource.TestStep{ResourceName: "openconduit_scope.upgrades", ImportState: true, ImportStateId: ws.ID + "/upgrades", ImportStateVerify: true, ImportStateVerifyIgnore: []string{"definition"}},
		resource.TestStep{Config: scopeConfig(f, ws, upgradesScope), ConfigPlanChecks: replaced, Check: gone},
		resource.TestStep{Config: raw("claude-code"), ConfigPlanChecks: replaced},
	))
}

func TestAScopeThatIsThereAlready(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := scopesWorkspace(f)
	ws.short = map[string]*fakeScope{"upgrades": {spec: map[string]any{"name": "Theirs", "agents": map[string]any{}, "triggers": []any{}}}}
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: scopeConfig(f, ws, upgradesScope), ExpectError: words("import it (terraform import")},
	))
}

// A scope 0.5 made has its agent's one `repository`, which the API still takes.
func TestAScopeFromBeforeRepositories(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := scopesWorkspace(f)
	config := scopeConfig(f, ws, upgradesScope)
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: config},
		resource.TestStep{
			PreConfig: func() {
				fixer := ws.short["upgrades"].spec["agents"].(map[string]any)["fixer"].(map[string]any)
				delete(fixer, "repositories")
				fixer["repository"], fixer["may"] = "acme/web", []any{"comment", "push"}
			},
			Config: config,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("openconduit_scope.upgrades", plancheck.ResourceActionUpdate),
				differsAt("openconduit_scope.upgrades", "agents"),
			}},
			Check: func(*terraform.State) error {
				fixer := ws.short["upgrades"].spec["agents"].(map[string]any)["fixer"].(map[string]any)
				if fixer["repository"] != nil || fixer["may"] != nil || fixer["repositories"] == nil {
					return fmt.Errorf("still has the old form: %v", fixer)
				}
				return nil
			},
		},
		resource.TestStep{Config: config, ConfigPlanChecks: noChanges},
	))
}

// differsAt passes when just these attributes of a resource are to change.
func differsAt(address string, names ...string) plancheck.PlanCheck {
	return differs{address, names}
}

func TestAnAPIsPathAsAnAttributes(t *testing.T) {
	for want, at := range map[string][]any{
		`agents["may"].model`:                  {"agents", "may", "model"},
		`agents["a"].may`:                      {"agents", "a", "may", 1.0},
		`agents["a"].repositories[1].may`:      {"agents", "a", "repositories", 1.0, "may", 0.0},
		`agents["a"].secrets["NPM"]`:           {"agents", "a", "secrets", "NPM"},
		`agents["a"].runner.memory_gb`:         {"agents", "a", "runner", "memoryGb"},
		`triggers[2].pull_requests.authors`:    {"triggers", 2.0, "pullRequests", "authors", 0.0},
		`triggers[0].webhook.signature.secret`: {"triggers", 0.0, "webhook", "signature", "secret"},
		`scripts["look"].calls`:                {"scripts", "look", "calls"},
		`at_once`:                              {"atOnce"},
		``:                                     {},
	} {
		if got := pathOf(at).String(); got != want {
			t.Errorf("%v is at %s, want %s", at, got, want)
		}
	}
}

type differs struct {
	address string
	names   []string
}

func (d differs) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, change := range req.Plan.ResourceChanges {
		if change.Address != d.address {
			continue
		}
		before, _ := change.Change.Before.(map[string]any)
		after, _ := change.Change.After.(map[string]any)
		got := []string{}
		for name, was := range before {
			if !reflect.DeepEqual(was, after[name]) {
				got = append(got, name)
			}
		}
		slices.Sort(got)
		slices.Sort(d.names)
		if !slices.Equal(got, d.names) {
			resp.Error = fmt.Errorf("%s changes %v, want %v", d.address, got, d.names)
		}
		return
	}
	resp.Error = fmt.Errorf("%s isn't in the plan", d.address)
}
