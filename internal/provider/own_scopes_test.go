package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// The scopes the docs have (examples/scopes), in a workspace made with them,
// against a real control plane and a real cell whose agents run. In Open
// Conduit's own repository, app-api's src/api/terraform-scopes.test.ts starts
// both and runs this. It's asked over OC_TF_ASIDES_URL to do what Terraform
// can't: agree to GitHub and Slack, have something start each agent and look at
// what that did, bring out a release, and change a scope in the dashboard.
func TestOwnScopes(t *testing.T) {
	if os.Getenv("OC_TF_SCOPES") == "" {
		t.Skip("run by app-api's src/api/terraform-scopes.test.ts")
	}
	aside := func(what string) string { return asideOf(t, what) }
	read := func(name string) string {
		raw, err := os.ReadFile("../../examples/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	// What the docs start with is the workspace and the first of the scopes.
	base, found := strings.CutSuffix(read("own-agent/main.tf"), read("scopes/dependabot.tf"))
	if !found {
		t.Fatal("examples/own-agent doesn't end with examples/scopes/dependabot.tf")
	}
	base += `
resource "openconduit_slack" "acme" {
  workspace_id = openconduit_workspace.acme.id
}
resource "openconduit_email" "acme" {
  workspace_id = openconduit_workspace.acme.id
}
resource "openconduit_secret" "npm" {
  workspace_id     = openconduit_workspace.acme.id
  name             = "npm-token"
  value_wo         = "s3cret-npm"
  value_wo_version = "1"
}
resource "openconduit_secret" "deploys" {
  workspace_id     = openconduit_workspace.acme.id
  name             = "deploys-signature"
  value_wo         = "s3cret-deploys"
  value_wo_version = "1"
}
`
	const slug = `slug = "acme"`
	base = strings.Replace(base, slug, slug+"\n  deletion_protection = false", 1)
	files, err := filepath.Glob("../../examples/scopes/*.tf")
	if err != nil || len(files) != 9 {
		t.Fatalf("%d examples, want 9: %v", len(files), err)
	}
	here, err := filepath.Abs("../../examples/scopes")
	if err != nil {
		t.Fatal(err)
	}
	scopes := func(but string) string {
		out := base
		for _, file := range files {
			if name := filepath.Base(file); name != but {
				out += strings.ReplaceAll(read("scopes/"+name), "${path.module}", here)
			}
		}
		// The stand-in for GitHub has a certificate that lasts a day.
		return strings.Replace(out, `"www.example.com"`, `"github.com"`, 1)
	}
	all := scopes("")
	for _, ours := range []string{"sha256", "runner_image", "openconduit.net", "openrouter", "claude-code-oauth-token"} {
		if strings.Contains(all, ours) {
			t.Errorf("the examples have %q, which is the platform's", ours)
		}
	}
	minutely := strings.NewReplacer(`"0 9 * * 1-5"`, `"* * * * *"`, `"7 * * * *"`, `"* * * * *"`).Replace(all)

	starts := func(what string) resource.TestStep {
		return resource.TestStep{PreConfig: func() { aside(what) }, Config: all, ConfigPlanChecks: noChanges}
	}
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: accFactories(),
		Steps: []resource.TestStep{
			// Nobody has agreed yet, and it says where to.
			{Config: all, ExpectError: words("isn't connected")},
			{PreConfig: func() { aside("consent") }, Config: all, Check: resource.ComposeTestCheckFunc(
				leaksNothing(os.Getenv("TF_VAR_claude_token"), "s3cret-npm", "s3cret-deploys"),
				func(s *terraform.State) error {
					url := s.RootModule().Resources["openconduit_scope.alarms"].Primary.Attributes["aws_sns_url"]
					if !strings.Contains(url, "/sns/alarms/") {
						return fmt.Errorf("the alarms' URL is %q", url)
					}
					return nil
				},
			)},
			{Config: all, ConfigPlanChecks: noChanges},
			starts("dependabot"),
			starts("slack"),
			starts("alarm"),
			// Every weekday at nine is a while off, so its time comes sooner.
			{Config: minutely, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				differsAt("openconduit_scope.standup", "triggers")}}},
			{PreConfig: func() { aside("schedule") }, Config: all},
			{
				PreConfig: func() {
					if changed := aside("release"); changed != "[true,true]" {
						t.Errorf("the release changed %s, so this shows nothing", changed)
					}
				},
				Config: all, ConfigPlanChecks: noChanges,
			},
			// Somebody changes one in the workspace: the plan has that scope's
			// agents and nothing else, and applying puts it back.
			{PreConfig: func() { aside("change") }, Config: all, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				differsAt("openconduit_scope.upgrades", "agents"),
				plancheck.ExpectResourceAction("openconduit_scope.help", plancheck.ResourceActionNoop)}}},
			{Config: all, ConfigPlanChecks: noChanges},
			{PreConfig: func() { aside("keep") }, Config: scopes("aws-alarm.tf")},
			{PreConfig: func() { aside("only-alarms-went") }, Config: scopes("aws-alarm.tf"), ConfigPlanChecks: noChanges},
			// What only the daemon knows is wrong is in the plan too.
			{Config: strings.Replace(all, `["push", "comment"]`, `["push", "github.pr.coment"]`, 1),
				PlanOnly: true, ExpectError: words("unregistered operation: github.pr.coment")},
		},
	})
}
