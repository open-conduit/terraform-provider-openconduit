package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// emailWait is how long an apply waits for a workspace to be given its Email.
// Mail that comes meanwhile is held for it, so not waiting loses nothing.
const emailWait = 3 * time.Minute

var (
	emailAddress = regexp.MustCompile(`^[^\s@]+@[^\s@]+$`)
	emailSender  = regexp.MustCompile(`^@?[^\s@]+\.[^\s@]+$|^[^\s@]+@[^\s@]+$`)
)

// sameAddress is an address or a domain as the API keeps it.
func sameAddress(s string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "@")
}

// Email, which a workspace has while the resource is there.
type emailResource struct{ step }

func newEmailResource() resource.Resource { return &emailResource{} }

type emailModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Answers     types.Bool   `tfsdk:"answers"`
	Senders     types.Set    `tfsdk:"senders"`
	Forwards    types.Set    `tfsdk:"forwards"`
	Automatic   types.Bool   `tfsdk:"automatic"`
	Force       types.Bool   `tfsdk:"force"`
	Address     types.String `tfsdk:"address"`
}

var (
	_ resource.ResourceWithImportState = (*emailResource)(nil)
	_ resource.ResourceWithConfigure   = (*emailResource)(nil)
)

func (r *emailResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_email"
}

func (r *emailResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A workspace's Email: an address of its own, which starts an agent when somebody writes to it. There's one in a workspace, and it's on for as long as this is there.\n\n" +
			"Destroying this turns Email off. The address stays the workspace's, so turning it on again gives the same one.",
		Attributes: map[string]schema.Attribute{
			"id":           idAttribute("The workspace's id."),
			"workspace_id": workspaceIDAttribute(),
			"answers":      boolSetting("Whether an agent of ours answers people who write. Email that's new has one. Without it, only agents of your own take what comes."),
			"senders": setSetting("Whose email agents listen to besides your organisation's members': addresses, and domains for everyone with an address there.",
				stringvalidator.RegexMatches(emailSender, "must be an address, such as ana@example.com, or a domain, such as example.com")),
			"forwards": setSetting("Addresses of your own that forward to the workspace's, which agents then answer for too.",
				stringvalidator.RegexMatches(emailAddress, "must be an address, such as help@example.com")),
			"automatic": boolSetting("Whether email a system sent, such as an invoice or an alert, starts agents too. Nothing ever answers it. At first, it doesn't."),
			"force":     forceAttribute("Whether turning Email off, or `answers` off, may cancel conversations that are still open."),
			"address":   idAttribute("The workspace's email address."),
		},
	}
}

// forceAttribute is how a configuration agrees to what the dashboard asks
// about before it does it.
func forceAttribute(what string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional: true, Computed: true, Default: booldefault.StaticBool(false),
		MarkdownDescription: what + " Until it's true, a change that would is refused, and says what it would take. Before a destroy, set it and apply first.",
	}
}

// settings gives the workspace what the plan says and it hasn't got.
func (r *emailResource) settings(ctx context.Context, m *emailModel, now client.Email) (client.Email, error) {
	ws := m.WorkspaceID.ValueString()
	var err error
	if known(m.Senders) && !difference(strs(m.Senders), now.Senders, sameAddress).Empty() {
		if now, err = r.d.api.SetEmailSenders(ctx, ws, strs(m.Senders)); err != nil {
			return now, err
		}
	}
	if known(m.Forwards) && !difference(strs(m.Forwards), now.Forwards, sameAddress).Empty() {
		if now, err = r.d.api.SetEmailForwards(ctx, ws, strs(m.Forwards)); err != nil {
			return now, err
		}
	}
	if known(m.Automatic) && m.Automatic.ValueBool() != now.Automatic {
		if now, err = r.d.api.SetEmailAutomatic(ctx, ws, m.Automatic.ValueBool()); err != nil {
			return now, err
		}
	}
	return now, nil
}

// given waits until the workspace has its Email.
func (r *emailResource) given(ctx context.Context, ws string, now client.Email, diags *diag.Diagnostics) (client.Email, error) {
	ctx, cancel := context.WithTimeout(ctx, emailWait)
	defer cancel()
	for now.State == "starting" {
		select {
		case <-ctx.Done():
			diags.AddWarning("The workspace is still being given its Email", "It's on, and what comes meanwhile is held. The Email page in the dashboard says when the workspace has it.")
			return now, nil
		case <-time.After(r.d.poll):
		}
		next, err := r.d.api.GetEmail(ctx, ws)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return now, err
		}
		now = next
	}
	switch now.State {
	case "taken":
		return now, fmt.Errorf("the workspace has a connection of its own called email. Give that another id, and apply again")
	case "updating":
		diags.AddWarning("Email waits for an update of the workspace", "It's on, and starts once the workspace has the update that brings it.")
	}
	return now, nil
}

// save is the state after a write: what the API has, as it was written.
func (m *emailModel) save(now client.Email, answers bool) error {
	senders, forwards := asWritten(m.Senders, now.Senders, sameAddress), asWritten(m.Forwards, now.Forwards, sameAddress)
	if known(m.Forwards) && !forwards.Equal(m.Forwards) {
		return fmt.Errorf("Email kept these forwards: %s. Take the workspace's own address out of forwards: it's there already", strings.Join(now.Forwards, ", "))
	}
	m.ID, m.Senders, m.Forwards = m.WorkspaceID, senders, forwards
	m.Automatic, m.Answers = types.BoolValue(now.Automatic), types.BoolValue(answers)
	m.Address = types.StringPointerValue(now.Address)
	return nil
}

func (r *emailResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan emailModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.turnOn(ctx, &plan, &resp.Diagnostics); err != nil {
		resp.Diagnostics.AddError("Couldn't turn Email on", explain(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *emailResource) turnOn(ctx context.Context, m *emailModel, diags *diag.Diagnostics) error {
	ws := m.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	var answers *bool
	if known(m.Answers) {
		answers = m.Answers.ValueBoolPointer()
	}
	now, err := r.d.api.TurnOnEmail(ctx, ws, answers, m.Force.ValueBool())
	if err != nil {
		return err
	}
	if now, err = r.settings(ctx, m, now); err != nil {
		return err
	}
	if now, err = r.given(ctx, ws, now, diags); err != nil {
		return err
	}
	does, err := r.d.api.GetEmailAnswers(ctx, ws)
	if err != nil {
		return err
	}
	return m.save(now, does)
}

func (r *emailResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state emailModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	change := func() error {
		ws := plan.WorkspaceID.ValueString()
		defer r.d.lock(ws)()
		if known(plan.Answers) && !plan.Answers.Equal(state.Answers) {
			if err := r.d.api.SetEmailAnswers(ctx, ws, plan.Answers.ValueBool(), plan.Force.ValueBool()); err != nil {
				return err
			}
		}
		now, err := r.d.api.GetEmail(ctx, ws)
		if err != nil {
			return err
		}
		if now, err = r.settings(ctx, &plan, now); err != nil {
			return err
		}
		if now, err = r.given(ctx, ws, now, &resp.Diagnostics); err != nil {
			return err
		}
		return plan.save(now, plan.Answers.ValueBool())
	}
	if err := change(); err != nil {
		resp.Diagnostics.AddError("Couldn't change Email", explain(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *emailResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state emailModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	now, err := r.d.api.GetEmail(ctx, ws)
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, func() { resp.State.RemoveResource(ctx) }, &resp.Diagnostics)
		return
	}
	if err == nil && (now.State == "off" || now.State == "stopping") {
		resp.State.RemoveResource(ctx)
		return
	}
	answers := false
	if err == nil {
		answers, err = r.d.api.GetEmailAnswers(ctx, ws)
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace's Email", explain(err))
		return
	}
	state.ID, state.Address = state.WorkspaceID, types.StringPointerValue(now.Address)
	state.Senders = asWritten(state.Senders, now.Senders, sameAddress)
	state.Forwards = asWritten(state.Forwards, now.Forwards, sameAddress)
	state.Automatic, state.Answers = types.BoolValue(now.Automatic), types.BoolValue(answers)
	if state.Force.IsNull() {
		state.Force = types.BoolValue(false)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *emailResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state emailModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	err := r.d.api.TurnOffEmail(ctx, ws, state.Force.ValueBool())
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, nil, &resp.Diagnostics)
	} else if err != nil {
		resp.Diagnostics.AddError("Couldn't turn Email off", explain(err))
	}
}

func (r *emailResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importWorkspace(ctx, req, resp)
}
