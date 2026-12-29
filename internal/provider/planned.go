package provider

import (
	"context"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// planned is what a plan has found so far that a workspace is to have. A scope
// is checked while it's planned, and what it names may be made by the same
// plan: Terraform plans that first where the one refers to the other.
type planned struct {
	repositories map[string]bool
	secrets      map[string]bool
	// scopes are the scopes' agents.
	scopes      map[string][]string
	connections map[string]bool
}

// plans notes something of a workspace. One that's still to be made has no id,
// and nothing is looked for in it.
func (d *deps) plans(workspace types.String, note func(*planned)) {
	if d == nil || !known(workspace) {
		return
	}
	d.workspaces.Lock()
	defer d.workspaces.Unlock()
	p := d.planned[workspace.ValueString()]
	if p == nil {
		p = &planned{repositories: map[string]bool{}, secrets: map[string]bool{}, scopes: map[string][]string{}, connections: map[string]bool{}}
		d.planned[workspace.ValueString()] = p
	}
	note(p)
}

// expects is what's planned, as the API takes it.
func (d *deps) expects(workspace types.String) client.Expected {
	out := client.Expected{Repositories: []string{}, Scopes: map[string][]string{}, Secrets: []string{}}
	d.plans(workspace, func(p *planned) {
		for name := range p.repositories {
			out.Repositories = append(out.Repositories, name)
		}
		for name := range p.secrets {
			out.Secrets = append(out.Secrets, name)
		}
		for name, agents := range p.scopes {
			out.Scopes[name] = agents
		}
	})
	slices.Sort(out.Repositories)
	slices.Sort(out.Secrets)
	return out
}

// noteName notes the resource's name, for a scope planned after it.
func (d *deps) noteName(ctx context.Context, req resource.ModifyPlanRequest, attribute string, in func(*planned) map[string]bool) {
	if d == nil || req.Plan.Raw.IsNull() {
		return
	}
	var ws, name types.String
	req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &ws)
	req.Plan.GetAttribute(ctx, path.Root(attribute), &name)
	if known(name) {
		d.plans(ws, func(p *planned) { in(p)[name.ValueString()] = true })
	}
}

func (r *githubRepositoryResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, _ *resource.ModifyPlanResponse) {
	r.d.noteName(ctx, req, "repository", func(p *planned) map[string]bool { return p.repositories })
}

func (r *secretResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, _ *resource.ModifyPlanResponse) {
	r.d.noteName(ctx, req, "name", func(p *planned) map[string]bool { return p.secrets })
}

func (r *elementResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.d == nil || req.Plan.Raw.IsNull() {
		return
	}
	r.checkPlan(ctx, req, &resp.Diagnostics)
	r.d.noteName(ctx, req, r.kind.keyAttr, func(p *planned) map[string]bool { return p.connections })
}

var (
	_ resource.ResourceWithModifyPlan = (*githubRepositoryResource)(nil)
	_ resource.ResourceWithModifyPlan = (*secretResource)(nil)
	_ resource.ResourceWithModifyPlan = (*elementResource)(nil)
)
