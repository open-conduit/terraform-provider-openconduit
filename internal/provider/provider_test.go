package provider

// Unit tests: the provider, through the Terraform CLI, against fakeAPI.
// They need a terraform binary (on PATH, or TF_ACC_TERRAFORM_PATH) and
// nothing else. Each has a fakeAPI and a working directory of its own, so
// they run at the same time. The acceptance suite against a real control
// plane and cell is acceptance_test.go.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

const secretValue = "s3cret-unit-value-never-in-state"

func factories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"openconduit": providerserver.NewProtocol6WithError(&ocProvider{
			version: "test",
			tuning: tuning{
				poll:  10 * time.Millisecond,
				sleep: func(context.Context, time.Duration) error { return nil },
			},
		}),
	}
}

// needsWriteOnly holds a test to the Terraform versions the provider
// supports: write-only attributes arrived in 1.11.
var needsWriteOnly = []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)}

func providerBlock(f *fakeAPI, token string) string {
	return fmt.Sprintf(`
provider "openconduit" {
  endpoint = %q
  token    = %q
}
`, f.srv.URL, token)
}

// teamConfig is a workspace made by Terraform, with a scope, a connection
// and a secret in it.
func teamConfig(f *fakeAPI, token, name, scopeName, secretVersion string) string {
	return providerBlock(f, token) + fmt.Sprintf(`
resource "openconduit_workspace" "team" {
  name                = %q
  deletion_protection = false
}

resource "openconduit_secret" "linear" {
  workspace_id     = openconduit_workspace.team.id
  name             = "linear-key"
  value_wo         = %q
  value_wo_version = %q
}

resource "openconduit_connection" "linear" {
  workspace_id  = openconduit_workspace.team.id
  connection_id = "linear"
  definition = jsonencode({
    type        = "linear"
    config      = {}
    secret_refs = { api_key = openconduit_secret.linear.reference }
  })
}

resource "openconduit_scope" "agents" {
  workspace_id = openconduit_workspace.team.id
  scope_id     = "agents"
  definition = jsonencode({
    name = %q
    bindings = [{ name = "agent", executor = "claude-code", config = { model = "anthropic/claude-sonnet-5.5" } }]
  })
}
`, name, secretValue+secretVersion, secretVersion, scopeName)
}

// noSecretsInState fails if any attribute in state holds the secret's value
// or a token.
func noSecretsInState(s *terraform.State) error {
	for _, m := range s.Modules {
		for addr, r := range m.Resources {
			for k, v := range r.Primary.Attributes {
				if strings.Contains(v, "s3cret") || strings.Contains(v, "occ_") {
					return fmt.Errorf("%s.%s holds a secret or a token", addr, k)
				}
			}
		}
	}
	return nil
}

func workspaceID(s *terraform.State) string {
	return s.RootModule().Resources["openconduit_workspace.team"].Primary.ID
}

func TestTheTeamExampleLifecycle(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	var wsID string
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		CheckDestroy: func(s *terraform.State) error {
			ws := f.get(wsID)
			if ws == nil || !ws.deleted {
				return fmt.Errorf("the workspace wasn't deleted")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// init, plan, apply.
				Config: teamConfig(f, tokenA, "Team", "Agents", "1"),
				Check: resource.ComposeTestCheckFunc(
					func(s *terraform.State) error { wsID = workspaceID(s); return nil },
					resource.TestCheckResourceAttr("openconduit_workspace.team", "status", "ready"),
					resource.TestCheckResourceAttr("openconduit_workspace.team", "org_id", orgA),
					resource.TestCheckResourceAttr("openconduit_secret.linear", "reference", "stored:linear-key"),
					resource.TestCheckNoResourceAttr("openconduit_secret.linear", "value_wo"),
					noSecretsInState,
					func(*terraform.State) error {
						ws := f.get(wsID)
						if ws.secrets["linear-key"] != secretValue+"1" {
							return fmt.Errorf("secret not set")
						}
						if got := f.scopeIDs(wsID); strings.Join(got, ",") != "workspace,agents" {
							return fmt.Errorf("scopes %v: the base scope must stay", got)
						}
						if f.scope(wsID, "agents")["name"] != "Agents" {
							return fmt.Errorf("scope not applied")
						}
						return nil
					},
				),
			},
			{
				// Re-plan: nothing to do, though the API filled `routes` in.
				Config: teamConfig(f, tokenA, "Team", "Agents", "1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				// Rename in place; the id and slug stay.
				Config: teamConfig(f, tokenA, "Team renamed", "Agents", "1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("openconduit_workspace.team", plancheck.ResourceActionUpdate),
					},
				},
				Check: func(*terraform.State) error {
					if f.get(wsID).Name != "Team renamed" {
						return fmt.Errorf("not renamed")
					}
					return nil
				},
			},
			{
				// Drift: the scope is changed in the dashboard. The plan
				// shows it and apply puts it back.
				PreConfig: func() {
					f.edit(wsID, func(doc map[string]any) {
						for _, s := range doc["scopes"].([]any) {
							if m := s.(map[string]any); m["id"] == "agents" {
								m["name"] = "Edited in the dashboard"
							}
						}
					})
				},
				Config: teamConfig(f, tokenA, "Team renamed", "Agents", "1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("openconduit_scope.agents", plancheck.ResourceActionUpdate),
					},
				},
				Check: func(*terraform.State) error {
					if f.scope(wsID, "agents")["name"] != "Agents" {
						return fmt.Errorf("drift not repaired")
					}
					return nil
				},
			},
			{
				// Drift: the scope and the secret are deleted outside
				// Terraform. Both are made again.
				PreConfig: func() {
					f.edit(wsID, func(doc map[string]any) {
						doc["scopes"] = doc["scopes"].([]any)[:1]
					})
					f.mu.Lock()
					delete(f.workspaces[wsID].secrets, "linear-key")
					f.mu.Unlock()
				},
				Config: teamConfig(f, tokenA, "Team renamed", "Agents", "1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("openconduit_scope.agents", plancheck.ResourceActionCreate),
						plancheck.ExpectResourceAction("openconduit_secret.linear", plancheck.ResourceActionCreate),
					},
				},
				Check: func(*terraform.State) error {
					if f.scope(wsID, "agents") == nil || f.get(wsID).secrets["linear-key"] == "" {
						return fmt.Errorf("not made again")
					}
					return nil
				},
			},
			{
				// A rotation: a new version sends the value again.
				Config: teamConfig(f, tokenA, "Team renamed", "Agents", "2"),
				Check: resource.ComposeTestCheckFunc(noSecretsInState, func(*terraform.State) error {
					if f.get(wsID).secrets["linear-key"] != secretValue+"2" {
						return fmt.Errorf("not rotated")
					}
					return nil
				}),
			},
			{
				// Import: the scope, the connection, the secret and the
				// workspace (by slug), as they run.
				ResourceName:            "openconduit_scope.agents",
				ImportState:             true,
				ImportStateIdFunc:       func(s *terraform.State) (string, error) { return workspaceID(s) + "/agents", nil },
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"definition"},
			},
			{
				ResourceName:      "openconduit_connection.linear",
				ImportState:       true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) { return workspaceID(s) + "/linear", nil },
				ImportStateVerify: true,
			},
			{
				ResourceName:            "openconduit_secret.linear",
				ImportState:             true,
				ImportStateIdFunc:       func(s *terraform.State) (string, error) { return workspaceID(s) + "/linear-key", nil },
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"value_wo", "value_wo_version"},
			},
			{
				ResourceName: "openconduit_workspace.team",
				ImportState:  true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					return s.RootModule().Resources["openconduit_workspace.team"].Primary.Attributes["slug"], nil
				},
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"deletion_protection"},
			},
		},
	})
}

// The workspace sign-up made, imported with an import block: a plan that
// writes the scope as it runs has nothing to do, and destroying the config
// leaves the workspace and everything Terraform didn't make.
func TestImportingTheSignUpWorkspace(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	cfg := providerBlock(f, tokenA) + fmt.Sprintf(`
import {
  to = openconduit_workspace.main
  id = "acme"
}

resource "openconduit_workspace" "main" {
  name = "Acme"
}

import {
  to = openconduit_scope.base
  id = "%[1]s/workspace"
}

resource "openconduit_scope" "base" {
  workspace_id = openconduit_workspace.main.id
  scope_id     = "workspace"
  definition   = jsonencode({ name = "Workspace", routes = [] })
}

resource "openconduit_scope" "ops" {
  workspace_id = openconduit_workspace.main.id
  scope_id     = "ops"
  definition   = jsonencode({ name = "Ops" })
}
`, ws.ID)
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		CheckDestroy: func(*terraform.State) error {
			if f.get(ws.ID).deleted {
				return fmt.Errorf("an imported workspace was deleted")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("openconduit_workspace.main", plancheck.ResourceActionNoop),
						plancheck.ExpectResourceAction("openconduit_scope.base", plancheck.ResourceActionNoop),
						plancheck.ExpectResourceAction("openconduit_scope.ops", plancheck.ResourceActionCreate),
					},
				},
				Check: resource.TestCheckResourceAttr("openconduit_workspace.main", "deletion_protection", "true"),
			},
			{
				Config:           cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				// Destroying with protection on is refused, and says why.
				Config:      cfg,
				Destroy:     true,
				ExpectError: regexp.MustCompile(`protected from deletion`),
			},
			{
				// Let go of the workspace and its base scope without
				// destroying them; the scope Terraform made goes.
				Config: providerBlock(f, tokenA) + `
removed {
  from = openconduit_workspace.main
  lifecycle { destroy = false }
}
removed {
  from = openconduit_scope.base
  lifecycle { destroy = false }
}
`,
				Check: func(*terraform.State) error {
					if got := strings.Join(f.scopeIDs(ws.ID), ","); got != "workspace" {
						return fmt.Errorf("scopes %s: only ops should have gone", got)
					}
					return nil
				},
			},
		},
	})
}

func TestACredentialForAnotherOrgIsRefused(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	scope := func(token string) string {
		return providerBlock(f, token) + fmt.Sprintf(`
resource "openconduit_scope" "ops" {
  workspace_id = %q
  scope_id     = "ops"
  definition   = jsonencode({ name = "Ops" })
}

resource "openconduit_secret" "s" {
  workspace_id = %q
  name         = "key"
  value_wo     = %q
}
`, ws.ID, ws.ID, secretValue)
	}
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{Config: scope(tokenA)},
			{
				// Org B's credential sees 404 for org A's workspace. The
				// provider refuses to read that as "deleted", which would
				// plan to make everything again.
				Config:      scope(tokenB),
				ExpectError: regexp.MustCompile(`managed under org "org-a"`),
			},
			{
				// Nor destroy them: a 404 to another org's credential
				// isn't "already gone".
				Config:      scope(tokenB),
				Destroy:     true,
				ExpectError: regexp.MustCompile(`managed under org "org-a"`),
			},
			{
				// Nor can it import org A's workspace.
				Config:        scope(tokenB),
				ResourceName:  "openconduit_scope.ops",
				ImportState:   true,
				ImportStateId: ws.ID + "/ops",
				ExpectError:   regexp.MustCompile(`404\s+not_found`),
			},
			{
				Config:           scope(tokenA),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
				Check:            noSecretsInState,
			},
		},
	})
	if ws.secrets["key"] != "" || hasScope(ws.config, "ops") {
		t.Fatal("destroy left what Terraform made")
	}
	if !hasScope(ws.config, "workspace") || ws.deleted {
		t.Fatal("destroy touched what Terraform didn't make")
	}
}

func TestRetriesAndConflicts(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	// Rate limited once on create, the cell asleep twice on a config read,
	// unreachable once on an apply.
	f.failNext("POST /v1/workspaces", 429, 1)
	f.failNext("GET /v1/workspaces/", 503, 2)
	f.failNext("PUT /v1/workspaces/", 502, 1)
	var wsID string
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{
				Config: teamConfig(f, tokenA, "Retried", "Agents", "1"),
				Check: func(s *terraform.State) error {
					wsID = workspaceID(s)
					f.mu.Lock()
					defer f.mu.Unlock()
					made := 0
					for _, ws := range f.workspaces {
						if ws.org == orgA {
							made++
						}
					}
					if made != 1 {
						return fmt.Errorf("%d workspaces made: a retried create must make one", made)
					}
					return nil
				},
			},
			{
				// Someone applies in the dashboard between the provider's
				// read and its apply: it reads again and applies over theirs,
				// keeping their change.
				PreConfig: func() {
					f.mu.Lock()
					f.beforeApply = func(ws *fakeWorkspace) {
						ws.config["scopes"] = append(ws.config["scopes"].([]any), map[string]any{"id": "dashboard", "name": "Dashboard", "routes": []any{}})
						ws.generation++
					}
					f.mu.Unlock()
				},
				Config: teamConfig(f, tokenA, "Retried", "Agents v2", "1"),
				Check: func(*terraform.State) error {
					if f.scope(wsID, "agents")["name"] != "Agents v2" || f.scope(wsID, "dashboard") == nil {
						return fmt.Errorf("scopes after a conflict: %v", f.scopeIDs(wsID))
					}
					return nil
				},
			},
		},
	})
	// An apply that landed but whose answer was lost: the retry meets a 412,
	// and the re-read finds the scope already there. It's ours, not a
	// conflict.
	ws := f.seed(orgA, "lost", "Lost")
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{{
			PreConfig: func() { f.mu.Lock(); f.loseApplies = 1; f.mu.Unlock() },
			Config: providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_scope" "s" {
  workspace_id = %q
  scope_id     = "landed"
  definition   = jsonencode({ name = "Landed" })
}
`, ws.ID),
			Check: func(*terraform.State) error {
				if f.scope(ws.ID, "landed") == nil {
					return fmt.Errorf("no scope")
				}
				return nil
			},
		}},
	})
	// A genuine 412: someone else makes the same scope in between. That's
	// theirs, and the create is refused rather than overwriting it.
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{{
			PreConfig: func() {
				f.mu.Lock()
				f.beforeApply = func(w *fakeWorkspace) {
					w.config["scopes"] = append(w.config["scopes"].([]any), map[string]any{"id": "raced", "name": "Theirs", "routes": []any{}})
					w.generation++
				}
				f.mu.Unlock()
			},
			Config: providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_scope" "s" {
  workspace_id = %q
  scope_id     = "raced"
  definition   = jsonencode({ name = "Mine" })
}
`, ws.ID),
			ExpectError: regexp.MustCompile(`already has scope\s+"raced"`),
		}},
	})
	if f.scope(ws.ID, "raced")["name"] != "Theirs" {
		t.Fatal("someone else's scope was overwritten")
	}
	// Not what each plan has a workspace check.
	if n := f.count("POST /v1/workspaces") - f.count("POST /v1/workspaces/"); n != 2 {
		t.Errorf("%d creates sent, want 2 (one 429, one retry)", n)
	}
}

func TestRefusalsAreClear(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	f.limit = 1
	scope := func(id, def string) string {
		return providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_scope" "s" {
  workspace_id = %q
  scope_id     = %q
  definition   = %s
}
`, ws.ID, id, def)
	}
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{
				Config:      providerBlock(f, tokenA) + `resource "openconduit_workspace" "w" { name = "Second" }`,
				ExpectError: regexp.MustCompile(`(?s)workspace_limit.*set\s+name\s+=\s+"Acme"`),
			},
			{
				Config:      scope("workspace", `jsonencode({ name = "Mine" })`),
				ExpectError: regexp.MustCompile(`(?s)already has scope "workspace".*import it`),
			},
			{
				// A secret made in the dashboard isn't overwritten.
				PreConfig: func() { f.mu.Lock(); ws.secrets["openrouter"] = "the dashboard's"; f.mu.Unlock() },
				Config: providerBlock(f, tokenA) + fmt.Sprintf(`
resource "openconduit_secret" "s" {
  workspace_id = %q
  name         = "openrouter"
  value_wo     = "mine"
}
`, ws.ID),
				ExpectError: regexp.MustCompile(`(?s)already has secret\s+"openrouter".*import it`),
			},
			{
				Config:      scope("ops", `jsonencode([1, 2])`),
				ExpectError: regexp.MustCompile(`must be a JSON object`),
			},
			{
				Config:      scope("ops", `jsonencode({ id = "other" })`),
				ExpectError: regexp.MustCompile(`leave "id" out`),
			},
			{
				Config:      providerBlock(f, "sk_live_nope") + `data "openconduit_workspaces" "all" {}`,
				ExpectError: regexp.MustCompile(`should start occ_`),
			},
			{
				Config:      providerBlock(f, "occ_revokedtoken0123456789") + `data "openconduit_workspaces" "all" {}`,
				ExpectError: regexp.MustCompile(`(?s)invalid_credential.*Issue a new one`),
			},
			{Config: scope("in-use", `jsonencode({ name = "Busy" })`)},
			{
				PreConfig:   func() { f.mu.Lock(); f.inUse = true; f.mu.Unlock() },
				Config:      providerBlock(f, tokenA),
				ExpectError: regexp.MustCompile(`(?s)scope_in_use.*cancel or finish it`),
			},
			{
				PreConfig: func() { f.mu.Lock(); f.inUse = false; f.mu.Unlock() },
				Config:    providerBlock(f, tokenA),
			},
		},
	})
	if ws.secrets["openrouter"] != "the dashboard's" {
		t.Fatal("a secret Terraform didn't make was overwritten")
	}
}

func TestDataSources(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t)
	ws := f.seed(orgA, "acme", "Acme")
	ws.FormerSlugs = []string{"acme-1a2b3c4d"}
	f.seed(orgB, "other", "Other")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{{
			Config: providerBlock(f, tokenA) + fmt.Sprintf(`
data "openconduit_workspaces" "all" {}
data "openconduit_workspace" "by_slug" { slug = "acme" }
data "openconduit_workspace" "by_former_slug" { slug = "acme-1a2b3c4d" }
data "openconduit_workspace_config" "c" { workspace_id = %q }
output "scopes" { value = join(",", [for s in jsondecode(data.openconduit_workspace_config.c.config_json).scopes : s.id]) }
`, ws.ID),
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttr("data.openconduit_workspaces.all", "org_id", orgA),
				resource.TestCheckResourceAttr("data.openconduit_workspaces.all", "workspaces.#", "1"),
				resource.TestCheckResourceAttr("data.openconduit_workspace.by_slug", "id", ws.ID),
				resource.TestCheckResourceAttr("data.openconduit_workspace.by_former_slug", "id", ws.ID),
				resource.TestCheckResourceAttr("data.openconduit_workspace.by_former_slug", "slug", "acme"),
				resource.TestCheckResourceAttr("data.openconduit_workspace_config.c", "generation", "1"),
				resource.TestCheckOutput("scopes", "workspace"),
			),
		}},
	})
}
