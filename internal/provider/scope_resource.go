package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/float64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// A scope: agents, what starts them, and what they may do. It's written in the
// short form, whose every attribute is somebody's own choice: the platform
// writes the rest of the scope and goes on updating it, so none of that is in a
// plan. Or, for what that can't say, it's written whole in `definition`, which
// is elementResource's.
type scopeResource struct {
	step
	raw elementResource
}

func newScopeResource() resource.Resource {
	return &scopeResource{raw: elementResource{kind: scopeKind}}
}

var (
	_ resource.ResourceWithImportState    = (*scopeResource)(nil)
	_ resource.ResourceWithConfigure      = (*scopeResource)(nil)
	_ resource.ResourceWithValidateConfig = (*scopeResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*scopeResource)(nil)
)

func (r *scopeResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	r.raw.Metadata(ctx, req, resp)
}

func (r *scopeResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.step.Configure(ctx, req, resp)
	r.raw.d = r.d
}

var (
	partName     = regexp.MustCompile(`^[a-z]([a-z0-9_]|-[a-z0-9_])*-?$`)
	hookName     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	hostName     = regexp.MustCompile(`^[A-Za-z0-9.-]+(:\d{1,5})?$`)
	loginName    = regexp.MustCompile(`^[^\s/*]+$`)
	aName        = []validator.String{
		stringvalidator.LengthBetween(1, 63),
		stringvalidator.RegexMatches(partName, "must be lower-case letters, digits, - and _, starting with a letter, with no --"),
	}
	aRepository = stringvalidator.RegexMatches(repositoryName, "must be owner/name")
)

func textSet(description string, each ...validator.String) schema.SetAttribute {
	a := schema.SetAttribute{ElementType: types.StringType, Optional: true, MarkdownDescription: description}
	if len(each) > 0 {
		a.Validators = []validator.Set{setvalidator.ValueStringsAre(each...)}
	}
	return a
}

func text(description string, checks ...validator.String) schema.StringAttribute {
	return schema.StringAttribute{Optional: true, MarkdownDescription: description,
		Validators: append([]validator.String{stringvalidator.LengthAtLeast(1)}, checks...)}
}

func needed(a schema.StringAttribute) schema.StringAttribute {
	a.Optional, a.Required = false, true
	return a
}

func block(description string, attributes map[string]schema.Attribute) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{Optional: true, MarkdownDescription: description, Attributes: attributes}
}

func (r *scopeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	agent := map[string]schema.Attribute{
		"instructions": text("What it does, in your words: a string, or `file(\"…\")`. `{number}` in it is the issue's or pull request's number."),
		"playbook":     text("Instead of `instructions`: a file of them in the repository, such as `docs/agents/upgrades.md`, or `work-issue`, which works an issue until its pull request is merged."),
		"repository":   text("The repository it works in, as `owner/name`: one of the workspace's. It may read all of it, its issues and its pull requests. With `push` in `may` it has a clone.", aRepository),
		"may": textSet("What it may do besides read. Each is a group: `comment`, `open_issues`, `close_issues`, `push`, `open_pull_requests`, `review`, `merge` or `ask_people` (it asks your team in the dashboard, and waits). " +
			"Or a single operation, such as `github.workflow.run`. It has nothing you don't name, but for reading its repository and answering where it was asked."),
		"model":    text("The model, such as `claude-opus-5-6`, or one of OpenRouter's, such as `openai/gpt-6-luna`. Left out, it's Claude Sonnet 5.5, or Codex's own choice."),
		"executor": text("What it runs on. `claude-code` and `codex` are coding agents, each on a runner of its own. `chat` answers at once and uses no runner, but has no shell and no files. Left out, it's Claude Code, or Codex if that's the only account the workspace has.", stringvalidator.OneOf("claude-code", "codex", "chat")),
		"runner": block("Its runner's size. Left out, it's 1 vCPU and 8 GB with a clone, else 0.5 and 1. A plan with smaller runners gives it the plan's.", map[string]schema.Attribute{
			"cpu":       schema.Float64Attribute{Optional: true, MarkdownDescription: "vCPUs.", Validators: []validator.Float64{float64validator.Between(0.25, 16)}},
			"memory_gb": schema.Float64Attribute{Optional: true, MarkdownDescription: "Memory, in GB.", Validators: []validator.Float64{float64validator.Between(0.5, 120)}},
		}),
		"timeout_minutes": schema.Int64Attribute{Optional: true, MarkdownDescription: "How long one turn may take. Left out, an hour.", Validators: []validator.Int64{int64validator.Between(1, 24*60)}},
		"secrets": schema.MapAttribute{ElementType: types.StringType, Optional: true,
			MarkdownDescription: "Variables its commands see, each with the name of the workspace's secret that has its value: `{ NPM_TOKEN = openconduit_secret.npm.name }`.",
			Validators:          []validator.Map{mapvalidator.KeysAre(stringvalidator.RegexMatches(variableName, "must be a variable's name"))}},
		"tools":    textSet("The MCP servers whose tools it has, by name. Add a server in the dashboard, under **MCP servers**."),
		"hosts":    textSet("Hosts it uses besides its model's and GitHub's, declared on its runner. Runners reach any public address today, whether it's listed or not.", stringvalidator.RegexMatches(hostName, "must be a host, such as registry.example.com")),
		"posts_in": textSet("The Slack channels it may post in, by name (`#ops`) or ID. It can always answer in a thread that started it."),
		"hands_to": textSet("The agents it may hand work to, and hear back from: one of this scope's by name, or another scope's as `scope/agent`. The other one works with its own access, and gives none of it away."),
	}
	repository := text("The repository, if it isn't the agent's.", aRepository)
	authors := func(description string) schema.SetAttribute {
		return textSet(description, stringvalidator.RegexMatches(loginName, "must be a GitHub login, such as dependabot[bot]"))
	}
	trigger := map[string]schema.Attribute{
		"agent": needed(text("The agent it starts.", aName...)),
		"issues": block("A GitHub issue that's open. Without `labels` it's every one, those open already included.", map[string]schema.Attribute{
			"repository": repository,
			"labels":     textSet("Only an issue with any of these labels."),
			"authors":    authors("Only issues by these people or bots, by GitHub login. Left out, it's your team's."),
		}),
		"pull_requests": block("A GitHub pull request that's open.", map[string]schema.Attribute{
			"repository": repository,
			"authors":    authors("Only pull requests by these people or bots, by GitHub login, such as `dependabot[bot]`. Left out, it's your team's."),
			"drafts":     schema.BoolAttribute{Optional: true, MarkdownDescription: "Whether a draft starts it. Left out, a draft waits until it's ready for review."},
		}),
		"slack": block("A mention of the app in a Slack channel it's in. The workspace's own Slack agent leaves that channel to this one.", map[string]schema.Attribute{
			"channel":       needed(text("The channel, by name (`#help`) or ID.")),
			"every_message": schema.BoolAttribute{Optional: true, MarkdownDescription: "Whether every message there starts it, and not only a mention."},
		}),
		"schedule": block("Set times.", map[string]schema.Attribute{
			"cron":      needed(text("The times, as five cron fields: `0 9 * * 1-5` is every weekday at nine.")),
			"time_zone": text("The time zone they're in, such as `Europe/London`. Left out, UTC."),
		}),
		"email": block("An email to the workspace's address. Turn Email on first (`openconduit_email`).", map[string]schema.Attribute{
			"addresses": textSet("Only what's sent to these addresses: the workspace's own, or ones that forward to it."),
		}),
		"aws_sns": block("What an SNS topic sends to `aws_sns_url`.", map[string]schema.Attribute{
			"alarms":        schema.BoolAttribute{Optional: true, MarkdownDescription: "Whether a CloudWatch alarm that fires starts it. Left out, it does."},
			"notifications": schema.BoolAttribute{Optional: true, MarkdownDescription: "Whether anything else the topic sends does. Left out, it doesn't."},
		}),
		"webhook": block("A POST from another service to the webhook's own URL, which `webhook_urls` has.", map[string]schema.Attribute{
			"name":            needed(text("Its name, which is in its URL.", stringvalidator.RegexMatches(hookName, "must be lower-case letters, digits, - and _, starting with a letter"))),
			"delivery_key":    text("Where a request says which it is, so that one sent twice counts once: `header:X-Delivery` or `body:/id`."),
			"correlation_key": text("Where a request says what it's about, so that the next about the same reaches the same agent: `header:NAME` or `body:/pointer`."),
			"signature": block("How to check a request's signature, an HMAC-SHA256 of its body.", map[string]schema.Attribute{
				"secret": needed(text("The name of the workspace's secret that signs it.")),
				"header": needed(text("The header the signature is in.")),
				"prefix": text("What comes before it there, such as `sha256=`."),
			}),
		}),
	}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Agents of your own in a workspace: what starts them, what they do and what they may do. Say only that. How they run, sign in and connect is the platform's, which keeps it up to date, so it's never in a plan.\n\n" +
			"A model, an operation, a repository, a channel or an agent that doesn't exist fails the plan, on its own line. A change somebody made in the dashboard shows in the plan on the attribute it's about, and applying puts yours back.\n\n" +
			"For what this can't say, write the scope whole in `definition` instead.\n\n" +
			"A scope that's there already is refused: import it instead (`<workspace_id>/<scope_id>`).",
		Attributes: map[string]schema.Attribute{
			"id":           idAttribute("`<workspace_id>/<scope_id>`."),
			"workspace_id": workspaceIDAttribute(),
			"scope_id": schema.StringAttribute{Required: true, PlanModifiers: replace,
				MarkdownDescription: "The scope's ID: lower-case letters, digits, `-` and `_`. Changing it replaces the scope.",
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)}},
			"name": text("What people see the scope as.", stringvalidator.LengthAtMost(200)),
			"agents": schema.MapNestedAttribute{Optional: true,
				MarkdownDescription: "The scope's agents, by name.",
				Validators:          []validator.Map{mapvalidator.SizeAtLeast(1), mapvalidator.KeysAre(aName...)},
				NestedObject:        schema.NestedAttributeObject{Attributes: agent}},
			"triggers": schema.ListNestedAttribute{Optional: true,
				MarkdownDescription: "What starts them, each with one thing beside `agent`. The first that matches takes it. Anyone who may start Work can also start an agent by hand or with the API, so a scope needs none.",
				Validators:          []validator.List{listvalidator.SizeAtMost(100)},
				NestedObject:        schema.NestedAttributeObject{Attributes: trigger}},
			"at_once": schema.Int64Attribute{Optional: true, Validators: []validator.Int64{int64validator.AtLeast(1)},
				MarkdownDescription: "How many of its agents run at once. Left out, as many as the workspace's plan allows."},
			"budgets": schema.ListNestedAttribute{Optional: true,
				MarkdownDescription: "What it may spend. Work over a budget waits.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"max":    schema.Float64Attribute{Required: true, MarkdownDescription: "The most it may spend.", Validators: []validator.Float64{float64validator.AtLeast(0)}},
					"unit":   text("What it's counted in. Left out, `usd`."),
					"per":    text("What each budget is for: the whole `scope`, each piece of `work` or each `person` who asks. Left out, the scope.", stringvalidator.OneOf("scope", "work", "person")),
					"period": text("How often it starts again: every `day`, `week` or `month`. Left out, it never does.", stringvalidator.OneOf("day", "week", "month")),
				}}},
			"can_read":           textSet("Other scopes whose Work its agents may follow, by ID."),
			"can_file_issues_in": textSet("Other scopes whose repositories its agents may open issues and comment in, by ID. They need `open_issues` or `comment` too."),
			"definition": schema.StringAttribute{Optional: true, CustomType: jsontypes.NormalizedType{},
				MarkdownDescription: "Instead of all the above: the whole scope as a JSON object (use `jsonencode`), without its `id`. It's what the daemon's own config has for a scope, such as `bindings`, `routes`, `extensions`, `authorization` and `secret_refs`. " +
					"Name secrets (`stored:<name>`), never their values. For our own runner image, write `platform` as a runner's `image`: each release brings the new one.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
					func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = req.PlanValue.IsNull() != req.StateValue.IsNull()
					}, "Writing the scope the other way replaces it.", "Writing the scope the other way replaces it.")}},
			"force": forceAttribute("Whether changing or destroying the scope may cancel its Work that's still open."),
			"changed_elsewhere": schema.ListAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "What somebody changed in the workspace that no attribute here is about, by where it is in the scope's config. Applying puts it back."},
			"aws_sns_url": schema.StringAttribute{Computed: true, Sensitive: true,
				MarkdownDescription: "With an `aws_sns` trigger: the HTTPS endpoint to subscribe the topic to. Whoever has it can start the agent."},
			"webhook_urls": schema.MapAttribute{Computed: true, Sensitive: true, ElementType: types.StringType,
				MarkdownDescription: "Each webhook's URL, by the webhook's name. Whoever has one can start the agent, unless the webhook checks a signature."},
		},
	}
}

var nothingElsewhere = types.ListValueMust(types.StringType, nil)

func isRaw(ctx context.Context, from interface {
	GetAttribute(context.Context, path.Path, any) diag.Diagnostics
}) bool {
	var definition jsontypes.Normalized
	from.GetAttribute(ctx, path.Root("definition"), &definition)
	return !definition.IsNull()
}

func (r *scopeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	short, err := specOf(req.Config.Raw)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the scope", err.Error())
		return
	}
	has := func(name string) bool { return short.body[camel(name)] != nil }
	if isRaw(ctx, req.Config) {
		for _, name := range specAttributes {
			if has(name) {
				resp.Diagnostics.AddAttributeError(path.Root(name), "Two scopes in one", "definition is the whole scope, so "+name+" goes in it, or definition goes.")
			}
		}
		r.raw.ValidateConfig(ctx, req, resp)
		return
	}
	if !short.unsure[join(nil)] && (!has("name") || !has("agents")) {
		resp.Diagnostics.AddError("The scope isn't finished", "Give it a name and its agents.")
	}
	triggers, _ := short.body["triggers"].([]any)
	for i, t := range triggers {
		one, _ := t.(map[string]any)
		if short.unsure[join([]any{"triggers", i})] || short.unsure[join(nil)] {
			continue
		}
		at := path.Root("triggers").AtListIndex(i)
		if kinds := len(one) - 1; kinds != 1 {
			resp.Diagnostics.AddAttributeError(at, "A trigger is one thing", fmt.Sprintf("Beside its agent, a trigger has one of issues, pull_requests, slack, schedule, email, aws_sns and webhook. This has %d: write one trigger for each.", kinds))
		}
	}
}

// report puts problems on the attributes they're about. While planning, what
// somebody has yet to connect is only a warning, as the same plan may do it,
// and `soften` has the rest be too.
func report(problems []client.Problem, planning, soften bool, diags *diag.Diagnostics) {
	for _, p := range problems {
		at := pathOf(p.Path)
		switch {
		case p.Severity == "warning":
			diags.AddAttributeWarning(at, "This may not do what you expect", p.Message)
		case p.Severity == "connect" && planning:
			diags.AddAttributeWarning(at, "Something has to be connected first", p.Message+" Applying this scope fails until it is.")
		case soften:
			diags.AddAttributeWarning(at, "The scope has a problem", p.Message+" It's left as it is until you change it.")
		default:
			diags.AddAttributeError(at, "The scope has a problem", p.Message)
		}
	}
}

func (r *scopeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.d == nil {
		return
	}
	var ws, id types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &ws)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("scope_id"), &id)...)
	short, err := specOf(req.Plan.Raw)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the scope", err.Error())
	}
	if resp.Diagnostics.HasError() {
		return
	}
	set := func(name string, v any) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), v)...)
	}
	if isRaw(ctx, req.Plan) {
		set("changed_elsewhere", types.ListNull(types.StringType))
		set("aws_sns_url", types.StringNull())
		set("webhook_urls", types.MapNull(types.StringType))
		r.raw.checkPlan(ctx, req, &resp.Diagnostics)
		r.d.plans(ws, func(p *planned) { p.scopes[id.ValueString()] = []string{} })
		return
	}
	set("changed_elsewhere", nothingElsewhere)
	r.planURLs(ctx, req, short, set)
	if id.IsUnknown() {
		return
	}
	expected := r.d.expects(ws)
	if len(short.unsure) == 0 || !short.unsure[join(nil)] {
		problems, err := r.d.api.CheckScope(ctx, ws.ValueString(), id.ValueString(), short.body, expected)
		switch {
		case err != nil && len(short.unsure) > 0:
			// A value it has to have isn't known yet. Applying checks again.
		case client.IsNotFound(err):
			// The workspace has gone: making the scope says so.
		case err != nil:
			resp.Diagnostics.AddError("Couldn't check the scope", explain(err))
		default:
			problems = slices.DeleteFunc(problems, func(p client.Problem) bool { return !short.isSure(p.Path) })
			same := false
			if !req.State.Raw.IsNull() {
				if was, err := specOf(req.State.Raw); err == nil {
					same, _ = alike(was.body, short.body)
				}
			}
			// What runs already mustn't stop a plan for something else.
			report(problems, true, same, &resp.Diagnostics)
		}
	}
	agents := []string{}
	if all, ok := short.body["agents"].(map[string]any); ok {
		for name := range all {
			agents = append(agents, name)
		}
	}
	r.d.plans(ws, func(p *planned) { p.scopes[id.ValueString()] = agents })
}

// planURLs keeps the URLs while the triggers that have them stay.
func (r *scopeResource) planURLs(ctx context.Context, req resource.ModifyPlanRequest, short spec, set func(string, any)) {
	aws, hooks := false, []string{}
	triggers, _ := short.body["triggers"].([]any)
	for _, t := range triggers {
		one, _ := t.(map[string]any)
		aws = aws || one["awsSns"] != nil
		if hook, ok := one["webhook"].(map[string]any); ok {
			name, _ := hook["name"].(string)
			hooks = append(hooks, name)
		}
	}
	url, urls := types.StringNull(), types.MapNull(types.StringType)
	if !req.State.Raw.IsNull() && len(short.unsure) == 0 {
		_ = req.State.GetAttribute(ctx, path.Root("aws_sns_url"), &url)
		_ = req.State.GetAttribute(ctx, path.Root("webhook_urls"), &urls)
	}
	switch {
	case !aws && len(short.unsure) == 0:
		url = types.StringNull()
	case url.IsNull():
		url = types.StringUnknown()
	}
	have := []string{}
	for name := range urls.Elements() {
		have = append(have, name)
	}
	slices.Sort(have)
	slices.Sort(hooks)
	if urls.IsNull() || !slices.Equal(have, hooks) {
		urls = types.MapUnknown(types.StringType)
		if len(hooks) == 0 && len(short.unsure) == 0 {
			urls = types.MapValueMust(types.StringType, nil)
		}
	}
	set("aws_sns_url", url)
	set("webhook_urls", urls)
}

// save puts a scope as the API has it in the state, over `like`: the plan it
// was made from, or the state before.
func (r *scopeResource) save(ctx context.Context, like tfsdk.State, now client.Scope, state *tfsdk.State, diags *diag.Diagnostics) {
	raw, err := withSpec(like.Raw, now.Spec)
	if err != nil {
		diags.AddError("Couldn't read the scope", err.Error())
		return
	}
	state.Raw = raw
	var ws, id types.String
	diags.Append(state.GetAttribute(ctx, path.Root("workspace_id"), &ws)...)
	diags.Append(state.GetAttribute(ctx, path.Root("scope_id"), &id)...)
	url := types.StringNull()
	if now.AWSSNSURL != "" {
		url = types.StringValue(now.AWSSNSURL)
	}
	urls := now.WebhookURLs
	if urls == nil {
		urls = map[string]string{}
	}
	changed := now.ChangedElsewhere
	if changed == nil {
		changed = []string{}
	}
	for name, v := range map[string]any{"id": ws.ValueString() + "/" + id.ValueString(), "aws_sns_url": url, "webhook_urls": urls, "changed_elsewhere": changed} {
		diags.Append(state.SetAttribute(ctx, path.Root(name), v)...)
	}
}

func (r *scopeResource) put(ctx context.Context, plan tfsdk.Plan, create bool, state *tfsdk.State, diags *diag.Diagnostics) {
	var ws, id types.String
	var force types.Bool
	diags.Append(plan.GetAttribute(ctx, path.Root("workspace_id"), &ws)...)
	diags.Append(plan.GetAttribute(ctx, path.Root("scope_id"), &id)...)
	diags.Append(plan.GetAttribute(ctx, path.Root("force"), &force)...)
	short, err := specOf(plan.Raw)
	if err != nil {
		diags.AddError("Couldn't read the scope", err.Error())
	}
	if diags.HasError() {
		return
	}
	defer r.d.lock(ws.ValueString())()
	now, err := r.d.api.PutScope(ctx, ws.ValueString(), id.ValueString(), short.body, create, force.ValueBool())
	if problems := client.ProblemsOf(err); len(problems) > 0 {
		report(problems, false, false, diags)
		return
	}
	if err != nil {
		failed := "Couldn't change the scope " + id.ValueString()
		hint := ""
		if create {
			failed = "Couldn't make the scope " + id.ValueString()
		}
		if client.HasCode(err, "scope_exists") {
			hint = fmt.Sprintf(" Terraform doesn't take over a scope it didn't make: import it (terraform import <address> %s/%s), or choose another scope_id.", ws.ValueString(), id.ValueString())
		}
		if client.HasCode(err, "not_connected") {
			hint = " Then run terraform apply again to finish: what doesn't depend on it is applied already."
		}
		diags.AddError(failed, explain(err)+hint)
		return
	}
	r.save(ctx, tfsdk.State{Raw: plan.Raw, Schema: plan.Schema}, now, state, diags)
}

// finishRaw fills in what elementResource knows nothing of.
func finishRaw(ctx context.Context, from interface {
	GetAttribute(context.Context, path.Path, any) diag.Diagnostics
}, state *tfsdk.State, diags *diag.Diagnostics) {
	if state.Raw.IsNull() || diags.HasError() {
		return
	}
	force := types.BoolNull()
	diags.Append(from.GetAttribute(ctx, path.Root("force"), &force)...)
	if !known(force) {
		force = types.BoolValue(false)
	}
	for name, v := range map[string]any{"force": force, "changed_elsewhere": types.ListNull(types.StringType), "aws_sns_url": types.StringNull(), "webhook_urls": types.MapNull(types.StringType)} {
		diags.Append(state.SetAttribute(ctx, path.Root(name), v)...)
	}
}

func (r *scopeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if isRaw(ctx, req.Plan) {
		r.raw.Create(ctx, req, resp)
		finishRaw(ctx, req.Plan, &resp.State, &resp.Diagnostics)
		return
	}
	r.put(ctx, req.Plan, true, &resp.State, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *scopeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if isRaw(ctx, req.Plan) {
		r.raw.Update(ctx, req, resp)
		finishRaw(ctx, req.Plan, &resp.State, &resp.Diagnostics)
		return
	}
	r.put(ctx, req.Plan, false, &resp.State, &resp.Diagnostics)
}

func (r *scopeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	readRaw := func() {
		r.raw.Read(ctx, req, resp)
		finishRaw(ctx, req.State, &resp.State, &resp.Diagnostics)
	}
	if isRaw(ctx, req.State) {
		readRaw()
		return
	}
	var ws, id, name types.String
	var force types.Bool
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &ws)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("scope_id"), &id)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("name"), &name)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("force"), &force)...)
	if resp.Diagnostics.HasError() {
		return
	}
	now, err := r.d.api.GetScope(ctx, ws.ValueString(), id.ValueString())
	if client.IsNotFound(err) {
		if name.IsNull() {
			// Imported, and not written in the short form.
			readRaw()
			return
		}
		r.lost(ctx, ws.ValueString(), req.Private, func() { resp.State.RemoveResource(ctx) }, &resp.Diagnostics)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the scope "+id.ValueString(), explain(err))
		return
	}
	r.save(ctx, req.State, now, &resp.State, &resp.Diagnostics)
	if force.IsNull() {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("force"), false)...)
	}
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *scopeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if isRaw(ctx, req.State) {
		r.raw.Delete(ctx, req, resp)
		return
	}
	var ws, id types.String
	var force types.Bool
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &ws)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("scope_id"), &id)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("force"), &force)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.d.lock(ws.ValueString())()
	err := r.d.api.DeleteScope(ctx, ws.ValueString(), id.ValueString(), force.ValueBool())
	switch {
	case client.IsNotFound(err):
		r.lost(ctx, ws.ValueString(), req.Private, nil, &resp.Diagnostics)
	case client.HasCode(err, "work_would_end"):
		resp.Diagnostics.AddError("Couldn't remove the scope "+id.ValueString(), err.Error()+" If that's what you want, set force = true, apply, and then destroy.")
	case err != nil:
		resp.Diagnostics.AddError("Couldn't remove the scope "+id.ValueString(), explain(err))
	}
}

func (r *scopeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	ws, id, ok := strings.Cut(req.ID, "/")
	if !ok || !uuidPattern.MatchString(ws) || id == "" {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import a scope as <workspace_id>/<scope_id>, not %q.", req.ID))
		return
	}
	// Reading it finds which way it was written.
	if _, err := r.d.api.GetScope(ctx, ws, id); err != nil {
		if !client.IsNotFound(err) {
			resp.Diagnostics.AddError("Couldn't read the scope", explain(err))
			return
		}
		r.raw.ImportState(ctx, req, resp)
		return
	}
	for name, v := range map[string]string{"id": req.ID, "workspace_id": ws, "scope_id": id} {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(name), v)...)
	}
}
