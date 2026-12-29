package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// external is Slack's own word for people in another Slack workspace.
const external = "external"

// Who agents listen to in Slack. Adding the app to Slack is a person's.
type slackResource struct{ step }

func newSlackResource() resource.Resource { return &slackResource{} }

type slackModel struct {
	ID               types.String `tfsdk:"id"`
	WorkspaceID      types.String `tfsdk:"workspace_id"`
	ListenToExternal types.Bool   `tfsdk:"listen_to_external"`
	TeamName         types.String `tfsdk:"team_name"`
}

var (
	_ resource.ResourceWithImportState = (*slackResource)(nil)
	_ resource.ResourceWithConfigure   = (*slackResource)(nil)
)

func (r *slackResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_slack"
}

func (r *slackResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Who a workspace's agents listen to in Slack. There's one in a workspace.\n\n" +
			"A person adds the app to Slack first, once, in the dashboard: Slack needs somebody to agree. Until then, applying this fails with the link to follow. Everything that doesn't depend on it still applies, and applying again finishes. Destroying this has agents listen to your own people alone, and leaves Slack connected, so applying again needs nobody. To take Slack out, choose **Disconnect Slack** in the dashboard.",
		Attributes: map[string]schema.Attribute{
			"id":                 idAttribute("The workspace's id."),
			"workspace_id":       workspaceIDAttribute(),
			"listen_to_external": boolSetting("Whether agents listen to people from other Slack workspaces too, in channels you share with them and in direct messages to the app. They can then ask for anything your own people can. At first, agents don't."),
			"team_name":          idAttribute("The Slack workspace's name."),
		},
	}
}

// notAdded is the one step a person has to take.
func (r *slackResource) notAdded(url string) (string, string) {
	return "Slack isn't connected yet", fmt.Sprintf("Slack needs somebody to agree, once. Open\n\n  %s\n\nand choose Add to Slack. Then run terraform apply again to finish. What doesn't depend on Slack is applied already.", url)
}

func (r *slackResource) set(ctx context.Context, m *slackModel) (summary, detail string) {
	ws := m.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	const failed = "Couldn't choose who agents listen to in Slack"
	slack, err := r.d.api.GetSlack(ctx, ws)
	if err != nil {
		return failed, explain(err)
	}
	if slack.Team == nil {
		return r.notAdded(slack.DashboardURL)
	}
	if known(m.ListenToExternal) {
		who := []string{}
		if m.ListenToExternal.ValueBool() {
			who = append(who, external)
		}
		if err := r.d.api.SetSlackAuthors(ctx, ws, who); err != nil {
			return failed, explain(err)
		}
	}
	who, err := r.d.api.GetSlackAuthors(ctx, ws)
	if err != nil {
		return failed, explain(err)
	}
	m.ID, m.TeamName = m.WorkspaceID, types.StringValue(slack.Team.Name)
	m.ListenToExternal = types.BoolValue(slices.Contains(who, external))
	return "", ""
}

func (r *slackResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan slackModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if summary, detail := r.set(ctx, &plan); summary != "" {
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *slackResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan slackModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.TeamName
	if summary, detail := r.set(ctx, &plan); summary != "" {
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	// One it was moved to since the plan shows from the next.
	plan.TeamName = name
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *slackResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state slackModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	slack, err := r.d.api.GetSlack(ctx, ws)
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, func() { resp.State.RemoveResource(ctx) }, &resp.Diagnostics)
		return
	}
	var who []string
	if err == nil && slack.Team != nil {
		who, err = r.d.api.GetSlackAuthors(ctx, ws)
	}
	if err != nil && !client.HasCode(err, "not_connected") {
		resp.Diagnostics.AddError("Couldn't read who agents listen to in Slack", explain(err))
		return
	}
	if err != nil || slack.Team == nil {
		// Disconnected: the next apply says where to add it again.
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID, state.TeamName = state.WorkspaceID, types.StringValue(slack.Team.Name)
	state.ListenToExternal = types.BoolValue(slices.Contains(who, external))
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *slackResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state slackModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	err := r.d.api.SetSlackAuthors(ctx, ws, []string{})
	switch {
	case err == nil, client.HasCode(err, "not_connected"):
	case client.IsNotFound(err):
		r.lost(ctx, ws, req.Private, nil, &resp.Diagnostics)
	default:
		resp.Diagnostics.AddError("Couldn't put back who agents listen to in Slack", explain(err))
	}
}

func (r *slackResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importWorkspace(ctx, req, resp)
}
