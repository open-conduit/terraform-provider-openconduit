package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// What agents may do on GitHub, in all of a workspace's repositories.
type githubResource struct{ step }

func newGitHubResource() resource.Resource { return &githubResource{} }

type githubModel struct {
	ID              types.String `tfsdk:"id"`
	WorkspaceID     types.String `tfsdk:"workspace_id"`
	WorkflowChanges types.Bool   `tfsdk:"allow_workflow_changes"`
}

var (
	_ resource.ResourceWithImportState = (*githubResource)(nil)
	_ resource.ResourceWithConfigure   = (*githubResource)(nil)
)

func (r *githubResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github"
}

func (r *githubResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "What a workspace's agents may do on GitHub, in all of its repositories. There's one in a workspace, and you need it only to change what it starts with.\n\n" +
			"The workspace must have a repository first, so take `workspace_id` from an `openconduit_github_repository`, as the example does. Destroying this lets agents change workflow files again.",
		Attributes: map[string]schema.Attribute{
			"id":                     idAttribute("The workspace's id."),
			"workspace_id":           workspaceIDAttribute(),
			"allow_workflow_changes": boolSetting("Whether agents may push changes to workflow files, in `.github/workflows`. They may until you say not."),
		},
	}
}

func (r *githubResource) set(ctx context.Context, m *githubModel) error {
	ws := m.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	if known(m.WorkflowChanges) {
		if err := r.d.api.SetWorkflowChanges(ctx, ws, m.WorkflowChanges.ValueBool()); err != nil {
			return err
		}
	}
	now, err := r.d.api.GetWorkflowChanges(ctx, ws)
	if err != nil {
		return err
	}
	m.ID, m.WorkflowChanges = m.WorkspaceID, types.BoolValue(now == nil || *now)
	return nil
}

func explainGitHub(err error) string {
	if client.HasCode(err, "no_repositories") {
		return err.Error() + " In the configuration, take this resource's workspace_id from an openconduit_github_repository, so that the repository is added first."
	}
	return explain(err)
}

func (r *githubResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan githubModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Couldn't set what agents may do on GitHub", explainGitHub(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *githubResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan githubModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Couldn't set what agents may do on GitHub", explainGitHub(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *githubResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state githubModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	now, err := r.d.api.GetWorkflowChanges(ctx, ws)
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, func() { resp.State.RemoveResource(ctx) }, &resp.Diagnostics)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read what agents may do on GitHub", explain(err))
		return
	}
	if now == nil {
		// Its last repository has gone, and this with it.
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID, state.WorkflowChanges = state.WorkspaceID, types.BoolValue(*now)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *githubResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state githubModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	err := r.d.api.SetWorkflowChanges(ctx, ws, true)
	switch {
	case err == nil, client.HasCode(err, "no_repositories"):
	case client.IsNotFound(err):
		r.lost(ctx, ws, req.Private, nil, &resp.Diagnostics)
	default:
		resp.Diagnostics.AddError("Couldn't put back what agents may do on GitHub", explain(err))
	}
}

func (r *githubResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importWorkspace(ctx, req, resp)
}
