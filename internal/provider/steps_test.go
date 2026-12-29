package provider

// The dashboard's steps as resources, against fakeAPI. acceptance_test.go does
// the whole of it against a real control plane and cell.

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func words(s string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(regexp.QuoteMeta(s), " ", `[\s│]+`))
}

var noChanges = resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

const wholeWorkspace = `
resource "openconduit_workspace" "this" {
  name                = "Acme"
  slug                = "acme-agents"
  deletion_protection = false
}

resource "openconduit_claude_code" "this" {
  workspace_id = openconduit_workspace.this.id
  token_wo     = "sk-ant-oat01-s3cret"
}

resource "openconduit_github_repository" "web" {
  workspace_id          = openconduit_workspace.this.id
  repository            = "Acme/Web"
  starters              = ["issue-to-pr", "pr-review"]
  reviewed_authors      = ["Dependabot[bot]"]
  readable_repositories = [openconduit_github_repository.shared.repository]
}

resource "openconduit_github_repository" "shared" {
  workspace_id = openconduit_workspace.this.id
  repository   = "Acme/shared"
}

resource "openconduit_github" "this" {
  workspace_id           = openconduit_github_repository.web.workspace_id
  allow_workflow_changes = false
}

resource "openconduit_slack" "this" {
  workspace_id       = openconduit_workspace.this.id
  listen_to_external = true
}

resource "openconduit_email" "this" {
  workspace_id = openconduit_workspace.this.id
  senders      = ["Example.com", "ana@partner.test"]
}
`

func stepsCase(f *fakeAPI, steps ...resource.TestStep) resource.TestCase {
	return resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		Steps:                    steps,
	}
}

func TestAWholeWorkspace(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	// One made at sign-up, and room for no other.
	f.limit = 1
	ws := f.seed(orgA, "acme", "Acme")
	config := providerBlock(f, tokenA) + wholeWorkspace
	consent := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		ws.account, ws.team = "acme", "Acme Slack"
	}
	resource.UnitTest(t, stepsCase(f,
		// Before anyone has agreed: both links, and the rest applied.
		resource.TestStep{Config: config, ExpectError: regexp.MustCompile(
			`(?s)(workspaces/` + ws.ID + `/github.*workspaces/` + ws.ID + `/slack|workspaces/` + ws.ID + `/slack.*workspaces/` + ws.ID + `/github)`)},
		resource.TestStep{
			PreConfig: func() {
				if ws.Slug != "acme-agents" || len(ws.claude) != 1 || ws.email == nil {
					t.Errorf("the first apply left %q, Claude %v, Email %v", ws.Slug, ws.claude, ws.email)
				}
				consent()
			},
			Config: config,
			Check: resource.ComposeTestCheckFunc(
				noSecretsInState,
				resource.TestCheckResourceAttr("openconduit_workspace.this", "id", ws.ID),
				resource.TestCheckResourceAttr("openconduit_claude_code.this", "sign_in", "plan"),
				resource.TestCheckResourceAttr("openconduit_slack.this", "team_name", "Acme Slack"),
				resource.TestCheckResourceAttr("openconduit_email.this", "address", "acme-x@email.example.test"),
				resource.TestCheckResourceAttr("openconduit_email.this", "answers", "true"),
				func(*terraform.State) error {
					web := ws.repos["Acme/Web"]
					if got := fmt.Sprint(web.starters, web.authors, web.reads, ws.workflows, ws.external, ws.email.senders); got != "[issue-to-pr pr-review] [Dependabot[bot]] [Acme/shared] false true [ana@partner.test example.com]" {
						return fmt.Errorf("the workspace has %s", got)
					}
					return nil
				},
			),
		},
		resource.TestStep{Config: config, ConfigPlanChecks: noChanges},
		// Changed in the dashboard: shown, and put back.
		resource.TestStep{
			PreConfig: func() {
				f.mu.Lock()
				defer f.mu.Unlock()
				ws.repos["Acme/Web"].starters = []string{"issue-to-pr", "ci-fixer"}
				ws.email.senders = []string{}
				ws.external = false
			},
			Config: config,
			Check: func(*terraform.State) error {
				if got := fmt.Sprint(ws.repos["Acme/Web"].starters, ws.email.senders, ws.external); got != "[issue-to-pr pr-review] [ana@partner.test example.com] true" {
					return fmt.Errorf("not put back: %s", got)
				}
				return nil
			},
		},
		// All but the workspace taken out, and put back with nobody's help.
		resource.TestStep{
			Config: providerBlock(f, tokenA) + strings.SplitAfterN(wholeWorkspace, "}\n", 2)[0],
			Check: func(*terraform.State) error {
				if len(ws.claude) != 0 || ws.repos != nil || ws.external || ws.email != nil {
					return fmt.Errorf("left behind: %+v", ws.fakeSteps)
				}
				if ws.account == "" || ws.team == "" {
					return fmt.Errorf("it disconnected GitHub or Slack")
				}
				return nil
			},
		},
		resource.TestStep{Config: config},
		resource.TestStep{Config: config, ConfigPlanChecks: noChanges},
	))
	if !ws.deleted {
		t.Error("destroying it left the workspace")
	}
	if n := f.count("POST /v1/workspaces"); n != 0 {
		t.Errorf("it asked for another workspace %d times", n)
	}
}

// What the configuration leaves out isn't Terraform's: it's neither reset when
// something that's there is taken over, nor shown as a change later.
func TestWhatIsLeftOutStays(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	ws.account, ws.team, ws.external = "acme", "Acme Slack", true
	ws.repos = map[string]*fakeRepo{"acme/web": {starters: []string{"ci-fixer"}, authors: []string{"renovate[bot]"}}}
	ws.email = &fakeEmail{senders: []string{"partner.test"}, forwards: []string{"help@acme.test"}, automatic: true}
	config := providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_github_repository" "web" {
  workspace_id = %[1]q
  repository   = "acme/web"
}
resource "openconduit_github" "this" { workspace_id = openconduit_github_repository.web.workspace_id }
resource "openconduit_slack" "this" { workspace_id = %[1]q }
resource "openconduit_email" "this" { workspace_id = %[1]q }
`, ws.ID)
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{
			Config: config,
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckTypeSetElemAttr("openconduit_github_repository.web", "starters.*", "ci-fixer"),
				resource.TestCheckTypeSetElemAttr("openconduit_github_repository.web", "reviewed_authors.*", "renovate[bot]"),
				resource.TestCheckResourceAttr("openconduit_slack.this", "listen_to_external", "true"),
				resource.TestCheckTypeSetElemAttr("openconduit_email.this", "senders.*", "partner.test"),
				resource.TestCheckResourceAttr("openconduit_email.this", "answers", "false"),
				resource.TestCheckResourceAttr("openconduit_email.this", "automatic", "true"),
			),
		},
		resource.TestStep{Config: config, ConfigPlanChecks: noChanges},
		resource.TestStep{
			Config:                  config,
			ResourceName:            "openconduit_github_repository.web",
			ImportState:             true,
			ImportStateId:           ws.ID + "/acme/web",
			ImportStateVerify:       true,
			ImportStateVerifyIgnore: []string{"force"},
		},
		resource.TestStep{
			Config:            config,
			ResourceName:      "openconduit_email.this",
			ImportState:       true,
			ImportStateId:     ws.ID,
			ImportStateVerify: true,
		},
	))
}

func TestOpenWorkIsCancelledOnlyWhenAgreed(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	ws.account = "acme"
	config := func(starters, answers string, force bool) string {
		return providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_github_repository" "web" {
  workspace_id = %[1]q
  repository   = "acme/web"
  starters     = [%[2]s]
  force        = %[4]t
}
resource "openconduit_email" "this" {
  workspace_id = %[1]q
  answers      = %[3]s
  force        = %[4]t
  depends_on   = [openconduit_github_repository.web]
}
`, ws.ID, starters, answers, force)
	}
	open := func(n int) func() {
		return func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			ws.openWork = n
		}
	}
	both := `"issue-to-pr", "pr-review"`
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: config(both, "true", false)},
		resource.TestStep{PreConfig: open(2), Config: config(`"issue-to-pr"`, "true", false), ExpectError: words("set force = true and apply again")},
		resource.TestStep{Config: config(both, "false", false), ExpectError: words("set force = true and apply again")},
		resource.TestStep{Config: providerBlock(f, tokenA), ExpectError: words("Couldn't turn Email off")},
		resource.TestStep{
			PreConfig: func() {
				if len(ws.repos["acme/web"].starters) != 2 || ws.openWork != 2 || ws.email == nil {
					t.Errorf("a refused change was made: %+v", ws.fakeSteps)
				}
				open(0)()
			},
			// Email goes first, and Work is opened again by the time the
			// repository does.
			Config: providerBlock(f, tokenA) + strings.Split(config(both, "true", false), `resource "openconduit_email"`)[0][len(providerBlock(f, tokenA)):],
		},
		resource.TestStep{PreConfig: open(3), Config: providerBlock(f, tokenA), ExpectError: words("cancel 3 pieces of Work that are still open")},
		resource.TestStep{
			PreConfig: func() {
				open(0)()
				ws.repos["acme/web"].other = []string{"nightly"}
			},
			Config: providerBlock(f, tokenA), ExpectError: words("delete what else was set up for the repository (nightly)"),
		},
		resource.TestStep{Config: strings.Split(config(both, "true", true), `resource "openconduit_email"`)[0]},
		resource.TestStep{
			PreConfig: open(1), Config: providerBlock(f, tokenA),
			Check: func(*terraform.State) error {
				if ws.repos != nil {
					return fmt.Errorf("still there: %+v", ws.repos)
				}
				return nil
			},
		},
	))
}

func TestRenewingClaude(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	config := func(token, version string) string {
		return providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_claude_code" "this" {
  workspace_id     = %q
  token_wo         = %q
  token_wo_version = %q
}
`, ws.ID, token, version)
	}
	signIns := func(want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if got := strings.Join(ws.claude, ","); got != want {
				return fmt.Errorf("the workspace has %q, want %q", got, want)
			}
			return nil
		}
	}
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: config("sk-ant-oat01-s3cret", "1"), Check: signIns("plan")},
		// Another token alone sends nothing.
		resource.TestStep{Config: config("sk-ant-api03-s3cret", "1"), ConfigPlanChecks: noChanges},
		// One of the other kind takes the first one's place.
		resource.TestStep{
			Config: config("sk-ant-api03-s3cret", "2"),
			Check: resource.ComposeTestCheckFunc(signIns("api_key"), noSecretsInState,
				resource.TestCheckResourceAttr("openconduit_claude_code.this", "sign_in", "api_key")),
		},
		resource.TestStep{
			PreConfig: func() { ws.claude = nil },
			Config:    config("sk-ant-api03-s3cret", "2"),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("openconduit_claude_code.this", plancheck.ResourceActionCreate),
			}},
		},
	))
	if len(ws.claude) != 0 {
		t.Errorf("destroying it left %v", ws.claude)
	}
}

func TestTakingOverAWorkspace(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	f.limit = 1
	ws := f.seed(orgA, "acme", "Acme")
	config := func(name string) string {
		return providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_workspace" "this" {
  name = %q
}
`, name)
	}
	resource.UnitTest(t, stepsCase(f,
		// No room for another: which one there is, and what to write for it.
		resource.TestStep{Config: config("Other"), ExpectError: words(`To manage Acme (acme), set name = "Acme".`)},
		resource.TestStep{Config: config("Acme"), Check: resource.ComposeTestCheckFunc(
			resource.TestCheckResourceAttr("openconduit_workspace.this", "id", ws.ID),
			resource.TestCheckResourceAttr("openconduit_workspace.this", "slug", "acme"),
		)},
		// It isn't Terraform's to destroy by accident.
		resource.TestStep{Config: providerBlock(f, tokenA), ExpectError: words("Workspace is protected from deletion")},
		resource.TestStep{Config: providerBlock(f, tokenA) + `
removed {
  from = openconduit_workspace.this
  lifecycle { destroy = false }
}
`},
	))
	if ws.deleted {
		t.Error("the workspace was deleted")
	}
}

// One that isn't ready isn't taken: Terraform would taint it, and the next
// apply would destroy it.
func TestAWorkspaceThatFailedIsNotTakenOver(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	ws.Status = "failed"
	config := providerBlock(f, tokenA) + `resource "openconduit_workspace" "this" { name = "Acme" }`
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: config, ExpectError: words("Terraform hasn't taken over workspace Acme")},
		resource.TestStep{
			PreConfig: func() { ws.Status = "ready" },
			Config:    config,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("openconduit_workspace.this", plancheck.ResourceActionCreate),
			}},
			Check: resource.TestCheckResourceAttr("openconduit_workspace.this", "id", ws.ID),
		},
		resource.TestStep{Config: providerBlock(f, tokenA) + `
removed {
  from = openconduit_workspace.this
  lifecycle { destroy = false }
}
`},
	))
}

// The API lists a name the config mentions though nobody has set it.
func TestASecretWithNoValueIsMade(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	ws.named = []string{"openrouter", "taken"}
	ws.secrets["taken"] = "theirs"
	config := func(name string) string {
		return providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_secret" "this" {
  workspace_id = %q
  name         = %q
  value_wo     = "s3cret"
}
`, ws.ID, name)
	}
	resource.UnitTest(t, stepsCase(f,
		resource.TestStep{Config: config("taken"), ExpectError: words(`already has secret "taken"`)},
		resource.TestStep{Config: config("openrouter"), Check: func(*terraform.State) error {
			if ws.secrets["openrouter"] != "s3cret" || ws.secrets["taken"] != "theirs" {
				return fmt.Errorf("the workspace has %v", ws.secrets)
			}
			return nil
		}},
		resource.TestStep{Config: config("openrouter"), ConfigPlanChecks: noChanges},
	))
}
