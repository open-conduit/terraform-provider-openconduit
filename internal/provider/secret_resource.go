package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// A secret is write-only, end to end: its value goes from the configuration
// to the API once, and is never in the plan, the state or a log. The API
// never reads a value back, so the provider can see that a secret exists and
// what references it, not whether its value changed.
type secretResource struct{ d *deps }

func newSecretResource() resource.Resource { return &secretResource{} }

type secretModel struct {
	ID             types.String `tfsdk:"id"`
	WorkspaceID    types.String `tfsdk:"workspace_id"`
	Name           types.String `tfsdk:"name"`
	ValueWO        types.String `tfsdk:"value_wo"`
	ValueWOVersion types.String `tfsdk:"value_wo_version"`
	Reference      types.String `tfsdk:"reference"`
	Store          types.String `tfsdk:"store"`
}

var (
	_ resource.ResourceWithImportState = (*secretResource)(nil)
	_ resource.ResourceWithConfigure   = (*secretResource)(nil)
)

func (r *secretResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (r *secretResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A secret in a workspace's secret store, referenced from config as `stored:<name>` or by its `reference` attribute. " +
			"Its value is write-only: Terraform sends it and never stores it in the plan or state, and the API never returns it. " +
			"So Terraform can't see a value changed outside it: change `value_wo_version` to send `value_wo` again. Needs Terraform 1.11 or later.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "`<workspace_id>/<name>`.",
			},
			"workspace_id": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				MarkdownDescription: "The workspace's id. Changing it replaces the secret.",
				Validators:          []validator.String{stringvalidator.RegexMatches(uuidPattern, "must be a workspace id (a UUID)")},
			},
			"name": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				MarkdownDescription: "The secret's name. Changing it replaces the secret.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 200)},
			},
			"value_wo": schema.StringAttribute{
				Required: true, WriteOnly: true, Sensitive: true,
				MarkdownDescription: "The value, write-only: sent when the secret is made and whenever `value_wo_version` changes, never stored. Pass it from a variable or an ephemeral resource.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 65536)},
			},
			"value_wo_version": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Any string; change it to send `value_wo` again (a rotation). Terraform can't compare a write-only value, so this is how it knows to.",
			},
			"reference": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "How config can refer to it, as the workspace's store names it. Config takes `stored:<name>` too.",
			},
			"store": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "The secret store it's kept in.",
			},
		},
	}
}

func (r *secretResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	d, err := depsFrom(req.ProviderData)
	if err != nil {
		resp.Diagnostics.AddError("Provider misconfigured", err.Error())
	}
	r.d = d
}

func (r *secretResource) put(ctx context.Context, m *secretModel, value types.String) error {
	if value.IsNull() || value.IsUnknown() {
		return fmt.Errorf("value_wo has no value: set it in the configuration")
	}
	ctx = r.d.api.Mask(ctx, value.ValueString())
	s, err := r.d.api.PutSecret(ctx, m.WorkspaceID.ValueString(), m.Name.ValueString(), value.ValueString())
	if err != nil {
		return err
	}
	m.ID = types.StringValue(m.WorkspaceID.ValueString() + "/" + m.Name.ValueString())
	m.Reference = types.StringValue(s.Reference)
	m.Store = types.StringValue(s.Store)
	// Never into state.
	m.ValueWO = types.StringNull()
	return nil
}

func (r *secretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A secret Terraform didn't make isn't taken over: setting it would
	// replace a value nobody can read back, and destroy would delete it.
	existing, err := r.d.api.ListSecrets(ctx, plan.WorkspaceID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Couldn't list the workspace's secrets", explain(err))
		return
	}
	for _, s := range existing {
		// The API also lists a name the config mentions and nobody has set:
		// there's no value there to lose.
		if s.Name == plan.Name.ValueString() && s.Resolves {
			resp.Diagnostics.AddError("Couldn't set the secret",
				fmt.Sprintf("Workspace %s already has secret %q. Terraform doesn't take over a secret it didn't make: import it (terraform import <address> %s/%s), or choose another name.",
					plan.WorkspaceID.ValueString(), s.Name, plan.WorkspaceID.ValueString(), s.Name))
			return
		}
	}
	if err := r.put(ctx, &plan, config.ValueWO); err != nil {
		resp.Diagnostics.AddError("Couldn't set the secret", explain(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *secretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.Reference, plan.Store = state.Reference, state.Store
	if !plan.ValueWOVersion.Equal(state.ValueWOVersion) {
		if err := r.put(ctx, &plan, config.ValueWO); err != nil {
			resp.Diagnostics.AddError("Couldn't set the secret", explain(err))
			return
		}
	}
	plan.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *secretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	secrets, err := r.d.api.ListSecrets(ctx, state.WorkspaceID.ValueString())
	if client.IsNotFound(err) {
		if gerr := confirmGone(ctx, r.d, recordedOrg(ctx, req.Private), "workspace "+state.WorkspaceID.ValueString()); gerr != nil {
			resp.Diagnostics.AddError("Workspace not found with this credential", gerr.Error())
			return
		}
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't list the workspace's secrets", explain(err))
		return
	}
	for _, s := range secrets {
		// Listed with no value, it was deleted, and the config still names it.
		if s.Name == state.Name.ValueString() && s.Resolves {
			state.ID = types.StringValue(state.WorkspaceID.ValueString() + "/" + s.Name)
			state.Reference = types.StringValue(s.Reference)
			state.Store = types.StringValue(s.Store)
			state.ValueWO = types.StringNull()
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			if recordedOrg(ctx, req.Private) == "" {
				resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
			}
			return
		}
	}
	tflog.Info(ctx, "secret removed outside Terraform: dropping it from state", map[string]any{"workspace_id": state.WorkspaceID.ValueString(), "name": state.Name.ValueString()})
	resp.State.RemoveResource(ctx)
}

func (r *secretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.d.api.DeleteSecret(ctx, state.WorkspaceID.ValueString(), state.Name.ValueString())
	if client.IsNotFound(err) {
		// Gone already, unless the credential is another org's.
		if gerr := confirmGone(ctx, r.d, recordedOrg(ctx, req.Private), "workspace "+state.WorkspaceID.ValueString()); gerr != nil {
			resp.Diagnostics.AddError("Workspace not found with this credential", gerr.Error())
		}
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't delete the secret", explain(err))
	}
}

func (r *secretResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	wsID, name, ok := strings.Cut(req.ID, "/")
	if !ok || !uuidPattern.MatchString(wsID) || name == "" {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import a secret as <workspace_id>/<name>, not %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), wsID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}
