package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

const (
	defaultCreateTimeout = 30 * time.Minute
	defaultDeleteTimeout = 30 * time.Minute
)

// What the API takes, checked at plan rather than halfway through an apply.
var slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type workspaceResource struct{ d *deps }

func newWorkspaceResource() resource.Resource { return &workspaceResource{} }

type workspaceModel struct {
	ID                 types.String   `tfsdk:"id"`
	Name               types.String   `tfsdk:"name"`
	Slug               types.String   `tfsdk:"slug"`
	OrgID              types.String   `tfsdk:"org_id"`
	Status             types.String   `tfsdk:"status"`
	Plan               types.String   `tfsdk:"plan"`
	CreatedAt          types.String   `tfsdk:"created_at"`
	DeletionProtection types.Bool     `tfsdk:"deletion_protection"`
	WaitForReady       types.Bool     `tfsdk:"wait_for_ready"`
	Timeouts           timeouts.Value `tfsdk:"timeouts"`
}

var (
	_ resource.ResourceWithImportState = (*workspaceResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*workspaceResource)(nil)
	_ resource.ResourceWithConfigure   = (*workspaceResource)(nil)
)

func (r *workspaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace"
}

func (r *workspaceResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A workspace, with its own config, secrets and Work. Destroying it destroys everything in it, so `deletion_protection` is on unless you turn it off.\n\n" +
			"Signing up makes your organisation's first workspace, and by default it may have only that one. So one with the same `slug`, or else the same `name`, is taken over rather than made again, and the plan says so. There's nothing to import.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "The workspace's id, a UUID that never changes.",
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The workspace's name. Changing it renames the workspace in place.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)},
			},
			"slug": schema.StringAttribute{
				Optional: true, Computed: true, PlanModifiers: keep,
				MarkdownDescription: "Its web address: the part before `.app.openconduit.net`. Left out, a new workspace gets the closest free to its name, and one that's there keeps its own. A workspace can move to a new address once every 28 days, and back to one it had at any time. Its old addresses still open it, and its `id` never changes.",
				Validators:          []validator.String{stringvalidator.RegexMatches(slugPattern, "must be lowercase letters, digits and hyphens, and start and end with a letter or digit")},
			},
			"org_id": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "The org it belongs to: the credential's.",
			},
			"status": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "`waitlisted`, `starting`, `ready`, `failed` or `stopping`. An asleep workspace is `ready`.",
			},
			"plan": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "Its billing plan. Billing is the dashboard's.",
			},
			"created_at": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				MarkdownDescription: "When it was made (RFC 3339).",
			},
			"deletion_protection": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "While true (the default), Terraform refuses to destroy the workspace. Set it false, and apply, before a destroy or a replacement.",
			},
			"wait_for_ready": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "Whether creating waits until the workspace is `ready` (true, the default), so resources in it can be made in the same run.",
			},
			"timeouts": timeouts.Attributes(ctx, timeouts.Opts{Create: true, Delete: true}),
		},
	}
}

func (r *workspaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	d, err := depsFrom(req.ProviderData)
	if err != nil {
		resp.Diagnostics.AddError("Provider misconfigured", err.Error())
	}
	r.d = d
}

func (m *workspaceModel) set(w client.Workspace, org string) {
	m.ID = types.StringValue(w.ID)
	m.Name = types.StringValue(w.Name)
	m.Slug = types.StringValue(w.Slug)
	m.Status = types.StringValue(w.Status)
	m.Plan = types.StringValue(w.Plan)
	m.CreatedAt = types.StringValue(w.CreatedAt)
	if org != "" {
		m.OrgID = types.StringValue(org)
	} else if m.OrgID.IsUnknown() {
		m.OrgID = types.StringNull()
	}
}

func (r *workspaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan workspaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := plan.Timeouts.Create(ctx, defaultCreateTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	org, err := r.d.api.OrgID(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the credential's org", err.Error())
		return
	}
	w, took, err := r.takeOrMake(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't create the workspace", r.explainLimit(ctx, err))
		return
	}
	if took {
		// Not saved until it's ready: Terraform would taint one that isn't,
		// and the next apply would destroy a workspace it didn't make.
		if plan.WaitForReady.ValueBool() {
			if w, err = r.waitReady(ctx, w); err != nil {
				resp.Diagnostics.AddError("The workspace isn't ready", fmt.Sprintf("Terraform hasn't taken over workspace %s (%s): %v", w.Name, w.ID, err))
				return
			}
		}
		plan.set(w, org)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	plan.set(w, org)
	// Saved before waiting, so a workspace that never gets ready is tainted
	// in state (and replaced or destroyed next run), never orphaned.
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !plan.WaitForReady.ValueBool() {
		return
	}
	w, err = r.waitReady(ctx, w)
	if w.ID != "" {
		plan.set(w, org)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	if err != nil {
		resp.Diagnostics.AddError("The workspace didn't get ready", err.Error())
	}
}

// existing is the workspace that's there already with the slug asked for, or
// else with the name, if just one has it.
func existing(list client.WorkspaceList, name, slug types.String) (client.Workspace, bool) {
	if s := slug.ValueString(); s != "" {
		if w, ok := list.BySlug(s); ok && w.Status != "stopping" {
			return w, true
		}
	}
	var named []client.Workspace
	for _, w := range list.Workspaces {
		if w.Name == name.ValueString() && w.Status != "stopping" {
			named = append(named, w)
		}
	}
	if len(named) != 1 {
		return client.Workspace{}, false
	}
	return named[0], true
}

// takeOrMake takes over the workspace that matches, with the name and slug
// asked for, or makes one. One at a time, so that two resources never have the
// same workspace.
func (r *workspaceResource) takeOrMake(ctx context.Context, plan workspaceModel) (w client.Workspace, took bool, err error) {
	r.d.workspaces.Lock()
	defer r.d.workspaces.Unlock()
	list, err := r.d.api.ListWorkspaces(ctx)
	if err != nil {
		return w, false, err
	}
	name, slug := plan.Name.ValueString(), plan.Slug.ValueString()
	if found, ok := existing(list, plan.Name, plan.Slug); ok && !r.d.taken[found.ID] {
		w = found
		if name == w.Name {
			name = ""
		}
		if slug == w.Slug {
			slug = ""
		}
		if name != "" || slug != "" {
			if w, err = r.d.api.UpdateWorkspace(ctx, w.ID, name, slug); err != nil {
				return w, false, err
			}
		}
		r.d.taken[w.ID] = true
		return w, true, nil
	}
	// One key for this create, so the client's own retries of a POST that
	// got no answer return the same workspace rather than a second.
	w, err = r.d.api.CreateWorkspace(ctx, name, slug, client.NewIdempotencyKey())
	if err == nil {
		r.d.taken[w.ID] = true
	}
	return w, false, err
}

// explainLimit is explain, and for an org with no room for another workspace,
// what to write to manage one it has.
func (r *workspaceResource) explainLimit(ctx context.Context, err error) string {
	if !client.HasCode(err, "workspace_limit") {
		return explain(err)
	}
	why := err.Error()
	if list, lerr := r.d.api.ListWorkspaces(ctx); lerr == nil {
		for _, w := range list.Workspaces {
			why += fmt.Sprintf(" To manage %s (%s), set name = %q.", w.Name, w.Slug, w.Name)
		}
	}
	return why
}

// waitReady polls until the workspace is ready, failed, or the context ends.
func (r *workspaceResource) waitReady(ctx context.Context, w client.Workspace) (client.Workspace, error) {
	for {
		switch w.Status {
		case "ready":
			return w, nil
		case "failed":
			return w, fmt.Errorf("workspace %s failed to start. Choose Try again on it in the dashboard, or delete it there. One this apply made is tainted, so the next apply replaces it (set deletion_protection = false first)", w.ID)
		case "stopping":
			return w, fmt.Errorf("workspace %s is being deleted", w.ID)
		}
		tflog.Info(ctx, "waiting for the workspace to be ready", map[string]any{"workspace_id": w.ID, "status": w.Status})
		select {
		case <-ctx.Done():
			why := fmt.Sprintf("workspace %s is still %s", w.ID, w.Status)
			if w.Waitlist != nil {
				why += fmt.Sprintf(", at position %d on the free pool's waitlist", w.Waitlist.Position)
			}
			return w, fmt.Errorf("%s when the create timeout ran out. It's tainted in state; raise timeouts.create, or set wait_for_ready = false", why)
		case <-time.After(r.d.poll):
		}
		next, err := r.d.api.GetWorkspace(ctx, w.ID)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				continue
			}
			return w, err
		}
		w = next
	}
}

func (r *workspaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	w, err := r.d.api.GetWorkspace(ctx, state.ID.ValueString())
	if client.IsNotFound(err) || (err == nil && w.Status == "stopping") {
		if gerr := confirmGone(ctx, r.d, state.OrgID.ValueString(), "workspace "+state.ID.ValueString()); gerr != nil {
			resp.Diagnostics.AddError("Workspace not found with this credential", gerr.Error())
			return
		}
		tflog.Info(ctx, "workspace gone: removing it from state", map[string]any{"workspace_id": state.ID.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace", explain(err))
		return
	}
	state.set(w, state.OrgID.ValueString())
	if state.OrgID.IsNull() || state.OrgID.ValueString() == "" {
		if org, oerr := r.d.api.OrgID(ctx); oerr == nil && org != "" {
			state.OrgID = types.StringValue(org)
		}
	}
	if state.DeletionProtection.IsNull() {
		state.DeletionProtection = types.BoolValue(true)
	}
	if state.WaitForReady.IsNull() {
		state.WaitForReady = types.BoolValue(true)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *workspaceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state workspaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var name, slug string
	if !plan.Name.Equal(state.Name) {
		name = plan.Name.ValueString()
	}
	if !plan.Slug.Equal(state.Slug) {
		slug = plan.Slug.ValueString()
	}
	if name != "" || slug != "" {
		w, err := r.d.api.UpdateWorkspace(ctx, state.ID.ValueString(), name, slug)
		if err != nil {
			resp.Diagnostics.AddError("Couldn't change the workspace", explain(err))
			return
		}
		plan.set(w, state.OrgID.ValueString())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *workspaceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueString()
	if state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError("Workspace is protected from deletion",
			fmt.Sprintf("Workspace %s (%s) has deletion_protection = true. Destroying it destroys its cell: its config, secrets, Work and history. To go ahead, set deletion_protection = false and apply, then destroy. To stop managing it without deleting it, use a `removed` block or `terraform state rm`.", state.Name.ValueString(), id))
		return
	}
	timeout, diags := state.Timeouts.Delete(ctx, defaultDeleteTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	_, err := r.d.api.DeleteWorkspace(ctx, id)
	if client.IsNotFound(err) {
		// Gone already, unless the credential is another org's.
		if gerr := confirmGone(ctx, r.d, state.OrgID.ValueString(), "workspace "+id); gerr != nil {
			resp.Diagnostics.AddError("Workspace not found with this credential", gerr.Error())
		}
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't delete the workspace", explain(err))
		return
	}
	for {
		_, err := r.d.api.GetWorkspace(ctx, id)
		if client.IsNotFound(err) {
			return
		}
		if err != nil && ctx.Err() == nil {
			resp.Diagnostics.AddError("Couldn't follow the workspace's deletion", explain(err))
			return
		}
		select {
		case <-ctx.Done():
			resp.Diagnostics.AddError("The workspace is still stopping",
				fmt.Sprintf("Workspace %s was deleted, but its cell hadn't gone when the delete timeout ran out. It won't come back: a later refresh drops it from state.", id))
			return
		case <-time.After(r.d.poll):
		}
	}
}

func (r *workspaceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := req.ID
	if !uuidPattern.MatchString(id) {
		// A slug: find it among the credential's workspaces.
		list, err := r.d.api.ListWorkspaces(ctx)
		if err != nil {
			resp.Diagnostics.AddError("Couldn't list workspaces", explain(err))
			return
		}
		w, found := list.BySlug(id)
		if !found {
			resp.Diagnostics.AddError("No such workspace", fmt.Sprintf("No workspace this credential can see has the id or slug %q.", id))
			return
		}
		id = w.ID
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("deletion_protection"), true)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("wait_for_ready"), true)...)
}

func (r *workspaceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.Plan.Raw.IsNull() {
		if req.State.Raw.IsNull() {
			r.sayTakenOver(ctx, req, resp)
		}
		return
	}
	if req.State.Raw.IsNull() {
		return
	}
	// A destroy: say what goes with it.
	var state workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddAttributeError(path.Root("deletion_protection"), "Workspace is protected from deletion",
			fmt.Sprintf("This plan would destroy workspace %s (%s), and deletion_protection is true. Set it false and apply first, or use a `removed` block to stop managing it without deleting it.", state.Name.ValueString(), state.ID.ValueString()))
		return
	}
	resp.Diagnostics.AddWarning("This destroys a workspace and everything in it",
		fmt.Sprintf("Workspace %s (%s) and its cell will be destroyed: its config, secrets, Work and history. A subscription ends with it, and the rest of the period isn't refunded. It can't be undone.", state.Name.ValueString(), state.ID.ValueString()))
}

// sayTakenOver warns, in a plan that makes a workspace, that it's one that is
// there already: from then on, destroying the resource destroys it.
func (r *workspaceResource) sayTakenOver(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var name, slug types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("slug"), &slug)...)
	if resp.Diagnostics.HasError() || name.IsUnknown() || r.d == nil {
		return
	}
	// Create asks again, and says if it can't.
	list, err := r.d.api.ListWorkspaces(ctx)
	if err != nil {
		return
	}
	if w, ok := existing(list, name, slug); ok {
		resp.Diagnostics.AddWarning("This takes over a workspace you have",
			fmt.Sprintf("%s (%s) is there already, so Terraform manages that one rather than making another. Nothing in it is removed. Destroying this resource later would destroy it, which deletion_protection refuses until you turn it off.", w.Name, w.Slug))
	}
}

func explain(err error) string {
	var e *client.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	hint := ""
	switch e.Code {
	case "workspace_limit":
		hint = " The organisation has as many workspaces as it may."
	case "work_would_end":
		hint = " To cancel it, set force = true and apply again. Otherwise wait until it has ended."
	case "repository_not_chosen":
		hint = " If Terraform manages that repository too, name it by its resource, such as openconduit_github_repository.shared.repository, so that it's added first."
	case "billing_unreachable":
		hint = " The workspace's subscription couldn't be ended, so it wasn't deleted. Run destroy again in a minute."
	case "forbidden":
		hint = " The credential's role or workspaces don't allow this: making and changing workspaces and what's in them, and reading their config and secrets (as a plan does), need an admin credential (making one needs it for every workspace)."
	case "invalid_credential", "unauthenticated":
		hint = " The credential is expired, revoked or wrong. Issue a new one and set OC_API_TOKEN."
	case "generation_conflict":
		hint = " Someone changed the workspace's config while Terraform was applying. Run plan again."
	}
	return err.Error() + hint
}
