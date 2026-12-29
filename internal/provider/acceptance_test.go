package provider

// The acceptance suite: the examples, with the Terraform CLI, against a real
// control plane and cell. In Open Conduit's own repository,
// app-api's src/api/terraform.test.ts starts both and runs this with
// OC_TF_ACC set; live, that repository's live-suites workflow runs it against
// the hosted API.
//
// It needs TF_ACC, TF_ACC_PROVIDER_NAMESPACE=open-conduit, OC_API_URL,
// OC_API_TOKEN (an org-wide admin credential), OC_TF_ACC_WORKSPACE (a
// workspace of that org with a running cell, such as the sign-up one),
// OC_TF_ACC_STRANGER_TOKEN (another org's), and TF_VAR_openrouter_key and
// TF_VAR_github_token (any values: they're only stored).

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/config"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

func accFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"openconduit": providerserver.NewProtocol6WithError(New("acc")()),
	}
}

// accProviders names the provider by its registry address, as the
// examples do (TF_ACC_PROVIDER_NAMESPACE=open-conduit).
const accProviders = `
terraform {
  required_providers {
    openconduit = { source = "open-conduit/openconduit" }
  }
}
`

func accEnv(t *testing.T, names ...string) map[string]string {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("acceptance tests run with TF_ACC set")
	}
	out := map[string]string{}
	for _, n := range names {
		v := os.Getenv(n)
		if v == "" {
			t.Fatalf("%s must be set for the acceptance suite", n)
		}
		out[n] = v
	}
	return out
}

func accClient(t *testing.T, token string) *client.Client {
	t.Helper()
	c, err := client.New(client.Config{Endpoint: os.Getenv(EnvEndpoint), Token: token, MaxRetries: 5})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// leaksNothing fails if any attribute in state holds a credential or the
// secret's value.
func leaksNothing(values ...string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		for _, m := range s.Modules {
			for addr, r := range m.Resources {
				for k, v := range r.Primary.Attributes {
					if strings.Contains(v, "occ_") {
						return fmt.Errorf("%s.%s holds a credential", addr, k)
					}
					for _, secret := range values {
						if secret != "" && strings.Contains(v, secret) {
							return fmt.Errorf("%s.%s holds a secret's value", addr, k)
						}
					}
				}
			}
		}
		return nil
	}
}

// changeScope applies a change to one scope through the API, as the
// dashboard would.
func changeScope(t *testing.T, api *client.Client, workspaceID, scopeID string, fn func(scopes []any, i int) []any) {
	t.Helper()
	ctx := context.Background()
	cfg, err := api.GetConfig(ctx, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	scopes, _ := cfg.Document["scopes"].([]any)
	at := -1
	for i, s := range scopes {
		if m, ok := s.(map[string]any); ok && m["id"] == scopeID {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("no scope %q", scopeID)
	}
	cfg.Document["scopes"] = fn(scopes, at)
	if _, err := api.ApplyConfig(ctx, workspaceID, cfg.Document, cfg.Generation, ""); err != nil {
		t.Fatal(err)
	}
}

func sorted(ids []string) string {
	out := append([]string{}, ids...)
	slices.Sort(out)
	return strings.Join(out, ",")
}

func scopeIDs(t *testing.T, api *client.Client, workspaceID string) []string {
	t.Helper()
	cfg, err := api.GetConfig(context.Background(), workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	scopes, _ := cfg.Document["scopes"].([]any)
	for _, s := range scopes {
		if m, ok := s.(map[string]any); ok {
			id, _ := m["id"].(string)
			ids = append(ids, id)
		}
	}
	return ids
}

// The minimal example: make a workspace, wait for it, re-plan clean, repair
// a rename made outside Terraform, import it, and destroy it.
func TestAccMinimalExample(t *testing.T) {
	env := accEnv(t, EnvToken)
	api := accClient(t, env[EnvToken])
	var id string
	vars := config.Variables{
		"name":                config.StringVariable("tf-acc minimal"),
		"deletion_protection": config.BoolVariable(false),
	}
	dir := config.StaticDirectory("../../examples/minimal")
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks: needsWriteOnly,
		CheckDestroy: func(*terraform.State) error {
			w, err := api.GetWorkspace(context.Background(), id)
			if client.IsNotFound(err) || (err == nil && w.Status == "stopping") {
				return nil
			}
			return fmt.Errorf("workspace %s still there after destroy: %v %v", id, w.Status, err)
		},
		Steps: []resource.TestStep{
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				Check: resource.ComposeTestCheckFunc(
					func(s *terraform.State) error {
						id = s.RootModule().Resources["openconduit_workspace.this"].Primary.ID
						return nil
					},
					resource.TestMatchResourceAttr("openconduit_workspace.this", "id", uuidPattern),
					resource.TestCheckResourceAttr("openconduit_workspace.this", "status", "ready"),
					resource.TestCheckResourceAttrSet("openconduit_workspace.this", "slug"),
					leaksNothing(),
				),
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				// Renamed in the dashboard: the plan shows it, apply puts it back.
				PreConfig: func() {
					if _, err := api.UpdateWorkspace(context.Background(), id, "renamed elsewhere", ""); err != nil {
						t.Fatal(err)
					}
				},
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("openconduit_workspace.this", plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					w, err := api.GetWorkspace(context.Background(), id)
					if err != nil || w.Name != "tf-acc minimal" {
						return fmt.Errorf("not repaired: %q %v", w.Name, err)
					}
					return nil
				},
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ResourceName:            "openconduit_workspace.this",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"deletion_protection"},
			},
		},
	})
}

// The team example, on the sign-up workspace and its real cell: scopes and
// a write-only secret made, re-planned clean, drift in the dashboard
// repaired, imported, and destroyed without touching the workspace or what
// the dashboard made.
func TestAccTeamExample(t *testing.T) {
	env := accEnv(t, EnvToken, "OC_TF_ACC_WORKSPACE", "TF_VAR_openrouter_key", "TF_VAR_github_token")
	api := accClient(t, env[EnvToken])
	wsID := env["OC_TF_ACC_WORKSPACE"]
	w, err := api.GetWorkspace(context.Background(), wsID)
	if err != nil {
		t.Fatal(err)
	}
	before := scopeIDs(t, api, wsID)
	vars := config.Variables{"workspace_slug": config.StringVariable(w.Slug)}
	dir := config.StaticDirectory("../../examples/team")
	secret := env["TF_VAR_openrouter_key"]
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks: needsWriteOnly,
		CheckDestroy: func(*terraform.State) error {
			after := scopeIDs(t, api, wsID)
			if strings.Join(after, ",") != strings.Join(before, ",") {
				return fmt.Errorf("scopes %v after destroy, %v before", after, before)
			}
			if _, err := api.GetWorkspace(context.Background(), wsID); err != nil {
				return fmt.Errorf("the workspace: %v", err)
			}
			secrets, err := api.ListSecrets(context.Background(), wsID)
			if err != nil {
				return err
			}
			for _, s := range secrets {
				if strings.HasPrefix(s.Name, "platform-") {
					return fmt.Errorf("secret %s is still there", s.Name)
				}
			}
			cfg, err := api.GetConfig(context.Background(), wsID)
			if err != nil {
				return err
			}
			if strings.Contains(fmt.Sprint(cfg.Document["connections"]), "platform-github") {
				return fmt.Errorf("the connection is still there")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				Check: resource.ComposeTestCheckFunc(
					// `aws-sm:oc/t/<workspace>/<name>` hosted; the local cell's
					// store is files.
					resource.TestMatchResourceAttr("openconduit_secret.openrouter", "reference", regexp.MustCompile(`^[a-z-]+:([^:]+/)?platform-openrouter$`)),
					resource.TestCheckNoResourceAttr("openconduit_secret.openrouter", "value_wo"),
					leaksNothing(secret),
					resource.TestCheckResourceAttr("openconduit_connection.github", "id", wsID+"/platform-github"),
					func(*terraform.State) error {
						// Made in parallel: either order.
						got := sorted(scopeIDs(t, api, wsID))
						want := sorted(append(append([]string{}, before...), "platform", "data-team"))
						if got != want {
							return fmt.Errorf("scopes %s, want %s", got, want)
						}
						return nil
					},
				),
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				// The scope renamed in the dashboard: repaired.
				PreConfig: func() {
					changeScope(t, api, wsID, "platform", func(scopes []any, i int) []any {
						scopes[i].(map[string]any)["name"] = "Changed in the dashboard"
						return scopes
					})
				},
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("openconduit_scope.platform", plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction("openconduit_scope.data", plancheck.ResourceActionNoop),
				}},
			},
			{
				// A scope removed in the dashboard: made again.
				PreConfig: func() {
					changeScope(t, api, wsID, "data-team", func(scopes []any, i int) []any {
						return append(scopes[:i:i], scopes[i+1:]...)
					})
				},
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("openconduit_scope.data", plancheck.ResourceActionCreate),
				}},
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ResourceName:      "openconduit_scope.platform",
				ImportState:       true,
				ImportStateId:     wsID + "/platform",
				ImportStateVerify: true,
				// Imported, the definition is the config as it runs, which
				// is equal to the one written but needn't be byte for byte.
				ImportStateVerifyIgnore: []string{"definition"},
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ResourceName:            "openconduit_connection.github",
				ImportState:             true,
				ImportStateId:           wsID + "/platform-github",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"definition"},
			},
			{
				ConfigDirectory: dir, ConfigVariables: vars, ProtoV6ProviderFactories: accFactories(),
				ResourceName:            "openconduit_secret.openrouter",
				ImportState:             true,
				ImportStateId:           wsID + "/platform-openrouter",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"value_wo", "value_wo_version"},
			},
		},
	})
}

// Another org's credential is refused: it can't read, import or take over
// this org's resources, and a 404 it gets is never read as "deleted".
func TestAccCrossTenant(t *testing.T) {
	env := accEnv(t, EnvToken, "OC_TF_ACC_WORKSPACE", "OC_TF_ACC_STRANGER_TOKEN")
	own, stranger := env[EnvToken], env["OC_TF_ACC_STRANGER_TOKEN"]
	wsID := env["OC_TF_ACC_WORKSPACE"]
	t.Cleanup(func() { _ = os.Setenv(EnvToken, own) })
	as := func(token string) func() { return func() { _ = os.Setenv(EnvToken, token) } }
	cfg := accProviders + fmt.Sprintf(`
resource "openconduit_scope" "tenant" {
  workspace_id = %q
  scope_id     = "tf-acc-tenant"
  definition   = jsonencode({ name = "Tenant check" })
}
`, wsID)
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: accFactories(),
		Steps: []resource.TestStep{
			{PreConfig: as(own), Config: cfg},
			{
				PreConfig:   as(stranger),
				Config:      cfg,
				ExpectError: regexp.MustCompile(`but it was managed under org`),
			},
			{
				PreConfig:     as(stranger),
				Config:        cfg,
				ResourceName:  "openconduit_scope.tenant",
				ImportState:   true,
				ImportStateId: wsID + "/tf-acc-tenant",
				ExpectError:   regexp.MustCompile(`404\s+not_found`),
			},
			{
				PreConfig:   as(stranger),
				Config:      accProviders + fmt.Sprintf(`data "openconduit_workspace" "theirs" { id = %q }`, wsID),
				ExpectError: regexp.MustCompile(`404\s+not_found`),
			},
			{
				PreConfig:        as(own),
				Config:           cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
		},
	})
}
