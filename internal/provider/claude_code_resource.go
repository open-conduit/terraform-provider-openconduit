package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// Connect Claude Code. Its token is write-only, as a secret's value is.
type claudeCodeResource struct{ step }

func newClaudeCodeResource() resource.Resource { return &claudeCodeResource{} }

type claudeCodeModel struct {
	ID             types.String `tfsdk:"id"`
	WorkspaceID    types.String `tfsdk:"workspace_id"`
	TokenWO        types.String `tfsdk:"token_wo"`
	TokenWOVersion types.String `tfsdk:"token_wo_version"`
	SignIn         types.String `tfsdk:"sign_in"`
}

var (
	_ resource.ResourceWithImportState = (*claudeCodeResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*claudeCodeResource)(nil)
	_ resource.ResourceWithConfigure   = (*claudeCodeResource)(nil)
)

func (r *claudeCodeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_claude_code"
}

func (r *claudeCodeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "What a workspace's agents sign in to Claude with: your Claude plan, or an Anthropic API key. It's checked with Anthropic before it's stored, and the agents run on it from then on.\n\n" +
			"It replaces one of the same kind that's connected already. The token is write-only: it's never in the plan or the state, and the API never returns it. Destroying this deletes it, and the agents go back to another model account if the workspace has one.",
		Attributes: map[string]schema.Attribute{
			"id":           idAttribute("The workspace's id."),
			"workspace_id": workspaceIDAttribute(),
			"token_wo": schema.StringAttribute{
				Required: true, WriteOnly: true, Sensitive: true,
				MarkdownDescription: "The token `claude setup-token` prints, or an Anthropic API key. It's sent when this is made and whenever `token_wo_version` changes. Pass it from a variable or an ephemeral resource.",
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"token_wo_version": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Any string. Change it to send `token_wo` again, such as when you renew it: Terraform can't compare a write-only value.",
			},
			"sign_in": idAttribute("Which one it is: `plan` or `api_key`."),
		},
	}
}

// ModifyPlan: another token may be of the other kind.
func (r *claudeCodeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("token_wo_version"), &plan)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("token_wo_version"), &state)...)
	if !plan.Equal(state) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("sign_in"), types.StringUnknown())...)
	}
}

func (r *claudeCodeResource) connect(ctx context.Context, m *claudeCodeModel, token types.String) error {
	if !known(token) {
		return fmt.Errorf("token_wo has no value: set it in the configuration")
	}
	defer r.d.lock(m.WorkspaceID.ValueString())()
	ctx = r.d.api.Mask(ctx, token.ValueString())
	now, err := r.d.api.ConnectClaudeCode(ctx, m.WorkspaceID.ValueString(), token.ValueString())
	if err != nil {
		return err
	}
	if now.SignIn == nil {
		return fmt.Errorf("the workspace took the token, and no agent signs in with it. Apply again")
	}
	was := m.SignIn.ValueString()
	m.ID = m.WorkspaceID
	m.SignIn = types.StringValue(*now.SignIn)
	m.TokenWO = types.StringNull()
	if was != "" && was != *now.SignIn {
		// It was the other kind, which is stored apart: this one replaces it.
		return r.d.api.DisconnectClaudeCode(ctx, m.WorkspaceID.ValueString(), was)
	}
	return nil
}

func (r *claudeCodeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config claudeCodeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.SignIn = types.StringNull()
	if err := r.connect(ctx, &plan, config.TokenWO); err != nil {
		resp.Diagnostics.AddError("Couldn't connect Claude Code", explain(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *claudeCodeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config claudeCodeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.SignIn = state.SignIn
	if !plan.TokenWOVersion.Equal(state.TokenWOVersion) {
		if err := r.connect(ctx, &plan, config.TokenWO); err != nil {
			resp.Diagnostics.AddError("Couldn't connect Claude Code", explain(err))
			return
		}
	}
	plan.TokenWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *claudeCodeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state claudeCodeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	now, err := r.d.api.GetClaudeCode(ctx, ws)
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, func() { resp.State.RemoveResource(ctx) }, &resp.Diagnostics)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read how agents sign in to Claude", explain(err))
		return
	}
	// Imported, it's the one in use.
	if !known(state.SignIn) && now.SignIn != nil {
		state.SignIn = types.StringValue(*now.SignIn)
	}
	if !slices.Contains(now.SignIns, state.SignIn.ValueString()) {
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID, state.TokenWO = state.WorkspaceID, types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *claudeCodeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state claudeCodeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	err := r.d.api.DisconnectClaudeCode(ctx, ws, state.SignIn.ValueString())
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, nil, &resp.Diagnostics)
	} else if err != nil {
		resp.Diagnostics.AddError("Couldn't disconnect Claude Code", explain(err))
	}
}

func (r *claudeCodeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importWorkspace(ctx, req, resp)
}
