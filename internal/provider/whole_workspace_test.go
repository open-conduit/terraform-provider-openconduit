package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// The complete example, from an organisation with no workspace, against a real
// control plane and a real cell. In Open Conduit's own repository, app-api's
// src/api/terraform-workspace.test.ts starts both and runs this. It isn't one
// of the TestAcc tests, which also run against the hosted API: there nobody
// could install the GitHub App and add Slack for it, which here is asked for
// at OC_TF_ASIDES_URL.
func TestWholeWorkspace(t *testing.T) {
	if os.Getenv("OC_TF_ASIDES_URL") == "" {
		t.Skip("run by app-api's src/api/terraform-workspace.test.ts")
	}
	api := accClient(t, os.Getenv(EnvToken))
	aside := func(what string) string { return asideOf(t, what) }
	example, err := os.ReadFile("../../examples/complete/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	whole := string(example)
	if strings.Contains(whole, "definition") {
		t.Error("the example has a raw definition")
	}
	// The one line a customer who wants it destroyed adds.
	const slug = `slug = "acme"`
	if !strings.Contains(whole, slug) {
		t.Fatalf("the example has no %s", slug)
	}
	whole = strings.Replace(whole, slug, slug+"\n  deletion_protection = false", 1)
	justWorkspace := whole[:strings.Index(whole, `resource "openconduit_claude_code"`)]

	var first string
	id := func() string {
		all, err := api.ListWorkspaces(context.Background())
		if err != nil || len(all.Workspaces) != 1 {
			t.Fatalf("%d workspaces, want 1: %v", len(all.Workspaces), err)
		}
		return all.Workspaces[0].ID
	}
	// Each apply before somebody has agreed: what needs nobody is done, and
	// it says where to go for the rest.
	links := regexp.MustCompile(`(?s)(/github\s.*/slack\s|/slack\s.*/github\s)`)
	beforeConsent := resource.TestStep{Config: whole, ExpectError: links}
	agreed := func() {
		ctx := context.Background()
		first = id()
		if on, err := api.GetEmail(ctx, first); err != nil || on.State != "on" {
			t.Errorf("Email is %q before anyone agreed, want on: %v", on.State, err)
		}
		if claude, err := api.GetClaudeCode(ctx, first); err != nil || claude.SignIn == nil || *claude.SignIn != "plan" {
			t.Errorf("Claude Code isn't on the plan before anyone agreed: %v", err)
		}
		aside("consent")
	}
	finished := resource.ComposeTestCheckFunc(
		leaksNothing(os.Getenv("TF_VAR_claude_token")),
		resource.TestCheckResourceAttr("openconduit_workspace.acme", "slug", "acme"),
		resource.TestCheckResourceAttr("openconduit_slack.acme", "listen_to_external", "true"),
		resource.TestCheckResourceAttr("openconduit_github_repository.web", "starters.#", "3"),
		resource.TestMatchOutput("email_address", regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)),
		func(s *terraform.State) error {
			if got := s.RootModule().Resources["openconduit_workspace.acme"].Primary.ID; got != first {
				return fmt.Errorf("the second apply finished %s, not the first's %s", got, first)
			}
			return nil
		},
	)
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks:   needsWriteOnly,
		ProtoV6ProviderFactories: accFactories(),
		CheckDestroy: func(*terraform.State) error {
			w, err := api.GetWorkspace(context.Background(), first)
			if client.IsNotFound(err) || (err == nil && w.Status == "stopping") {
				return nil
			}
			return fmt.Errorf("workspace %s is still there: %q %v", first, w.Status, err)
		},
		Steps: []resource.TestStep{
			beforeConsent,
			{PreConfig: agreed, Config: whole, Check: finished},
			{PreConfig: func() { aside("made") }, Config: whole, ConfigPlanChecks: noChanges},
			{
				PreConfig: func() {
					if changed := aside("release"); changed != "[true,true]" {
						t.Errorf("the release changed %s, so this shows nothing", changed)
					}
				},
				Config: whole, ConfigPlanChecks: noChanges,
			},
			// Every step undone, and done again: nobody has to agree twice.
			{Config: justWorkspace},
			{Config: whole, Check: finished},
			{Config: whole, ConfigPlanChecks: noChanges},
			// And the workspace itself, which a person connects anew.
			{Config: whole, Destroy: true},
			beforeConsent,
			{PreConfig: agreed, Config: whole, Check: finished},
			{Config: whole, ConfigPlanChecks: noChanges},
		},
	})
}

// asideOf has the test that runs this one do something, and gives its answer.
func asideOf(t *testing.T, what string) string {
	t.Helper()
	res, err := http.Post(os.Getenv("OC_TF_ASIDES_URL")+"/"+what, "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	said, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d %s %v", what, res.StatusCode, said, err)
	}
	return string(said)
}
