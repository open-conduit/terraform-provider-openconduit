package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// A repository agents work on, with its starters. Installing the GitHub App is
// a person's.
type githubRepositoryResource struct{ step }

func newGitHubRepositoryResource() resource.Resource { return &githubRepositoryResource{} }

type githubRepositoryModel struct {
	ID              types.String `tfsdk:"id"`
	WorkspaceID     types.String `tfsdk:"workspace_id"`
	Repository      types.String `tfsdk:"repository"`
	Starters        types.Set    `tfsdk:"starters"`
	ReviewedAuthors types.Set    `tfsdk:"reviewed_authors"`
	Reads           types.Set    `tfsdk:"readable_repositories"`
	Force           types.Bool   `tfsdk:"force"`
}

var (
	_ resource.ResourceWithImportState = (*githubRepositoryResource)(nil)
	_ resource.ResourceWithConfigure   = (*githubRepositoryResource)(nil)
)

func (r *githubRepositoryResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_github_repository"
}

func (r *githubRepositoryResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A repository a workspace's agents work on, and the starters that are on for it.\n\n" +
			"A person installs the GitHub App on the account first, once, in the dashboard: GitHub needs somebody to agree. Until then, applying this fails with the link to follow. Everything that doesn't depend on it still applies, and applying again finishes. Agents push to what you add, so whoever connected the App must be able to push to it on GitHub.\n\n" +
			"A repository that's added already is taken over. Destroying this takes it out of the workspace with its starters, and leaves the App installed.",
		Attributes: map[string]schema.Attribute{
			"id":           idAttribute("`<workspace_id>/<repository>`."),
			"workspace_id": workspaceIDAttribute(),
			"repository": schema.StringAttribute{
				Required: true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
					// GitHub's names ignore case, so another spelling is the
					// same repository.
					func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = !strings.EqualFold(req.PlanValue.ValueString(), req.StateValue.ValueString())
					}, "Another repository replaces this one.", "Another repository replaces this one.")},
				MarkdownDescription: "The repository, as `owner/name`. Another one replaces it.",
				Validators:          []validator.String{stringvalidator.RegexMatches(repositoryName, "must be owner/name")},
			},
			"starters":         setSetting("The starters that are on: `issue-to-pr` turns issues into pull requests, `pr-review` reviews pull requests, `ci-fixer` files an issue when the default branch fails its checks, for `issue-to-pr` to fix, and `scheduled-job` writes a triage note every Monday."),
			"reviewed_authors": setSetting("Whose pull requests `pr-review` takes besides your team's, by GitHub login, such as `dependabot[bot]`."),
			"readable_repositories": setSetting("Which of the workspace's other repositories our agents on this one may read, as `owner/name`, for a private submodule or dependency: the starters', Slack's and Email's. An agent in an `openconduit_scope` isn't given these: it reads the ones in its own `repositories`. Anyone who can start one of ours here can have it show them what's there. Name one Terraform manages by its resource, so that it's added first.",
				stringvalidator.RegexMatches(repositoryName, "must be owner/name")),
			"force": forceAttribute("Whether taking the repository out, or turning a starter off, may cancel Work that's still open, and take what else was set up for the repository."),
		},
	}
}

// installation is the App on the account the repository is in, and whether the
// workspace has the repository.
func installation(gh client.GitHub, repository string) (found *client.Installation, chosen bool) {
	owner, _, _ := strings.Cut(repository, "/")
	for i, in := range gh.Installations {
		if slices.ContainsFunc(in.Repositories, func(r string) bool { return strings.EqualFold(r, repository) }) {
			return &gh.Installations[i], true
		}
		if strings.EqualFold(in.Account, owner) {
			found = &gh.Installations[i]
		}
	}
	return found, false
}

type refusal struct{ summary, detail string }

// add has the workspace work on the repository, unless it does.
func (r *githubRepositoryResource) add(ctx context.Context, ws, repository string) *refusal {
	failed := "Couldn't add " + repository
	gh, err := r.d.api.GetGitHub(ctx, ws)
	if err != nil {
		return &refusal{failed, explain(err)}
	}
	in, chosen := installation(gh, repository)
	if chosen {
		return nil
	}
	if in == nil {
		owner, _, _ := strings.Cut(repository, "/")
		return &refusal{"GitHub isn't connected yet", fmt.Sprintf("GitHub needs somebody to agree, once. Open\n\n  %s\n\nand install our GitHub App on %s, with access to %s. Then run terraform apply again to finish. What doesn't depend on GitHub is applied already.", gh.DashboardURL, owner, repository)}
	}
	if err := r.d.api.AddRepository(ctx, ws, in.ID, repository); err != nil {
		return &refusal{failed, explain(err)}
	}
	return nil
}

// settle gives the repository the settings the plan has and it hasn't got, and
// puts in the model what it then has.
func (r *githubRepositoryResource) settle(ctx context.Context, m *githubRepositoryModel, diags *diag.Diagnostics) error {
	ws, repository := m.WorkspaceID.ValueString(), m.Repository.ValueString()
	now, reads, err := r.read(ctx, ws, repository)
	if err != nil {
		return err
	}
	var starters, authors client.Change
	none := client.Change{Add: []string{}, Remove: []string{}}
	starters, authors = none, none
	if known(m.Starters) {
		starters = difference(strs(m.Starters), now.Starters, exactly)
	}
	if known(m.ReviewedAuthors) {
		authors = difference(strs(m.ReviewedAuthors), now.ReviewAuthors, strings.ToLower)
	}
	changed := false
	if !starters.Empty() || !authors.Empty() {
		changed = true
		missing, err := r.d.api.ChangeStarters(ctx, ws, repository, starters, authors, m.Force.ValueBool())
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			diags.AddWarning("Make a label on GitHub", fmt.Sprintf("GitHub wouldn't let us make the label %s in %s. An agent takes an issue once it has that label, so make it there.", strings.Join(missing, ", "), repository))
		}
	}
	if known(m.Reads) && !difference(strs(m.Reads), reads, strings.ToLower).Empty() {
		changed = true
		if err := r.d.api.SetReads(ctx, ws, repository, strs(m.Reads)); err != nil {
			return err
		}
	}
	if changed {
		if now, reads, err = r.read(ctx, ws, repository); err != nil {
			return err
		}
	}
	return m.save(now, reads)
}

func (r *githubRepositoryResource) read(ctx context.Context, ws, repository string) (client.RepositoryStarters, []string, error) {
	all, err := r.d.api.GetStarters(ctx, ws)
	if err != nil {
		return client.RepositoryStarters{}, nil, err
	}
	reads, err := r.d.api.GetReads(ctx, ws)
	if err != nil {
		return client.RepositoryStarters{}, nil, err
	}
	for _, one := range all {
		if strings.EqualFold(one.FullName, repository) {
			return one, reads[strings.ToLower(repository)], nil
		}
	}
	return client.RepositoryStarters{FullName: repository}, reads[strings.ToLower(repository)], nil
}

// save puts what the repository has in the model, as the configuration spells
// it. What was asked for and isn't there is an error.
func (m *githubRepositoryModel) save(now client.RepositoryStarters, reads []string) error {
	for _, part := range []struct {
		what string
		set  *types.Set
		have []string
		same func(string) string
	}{
		{"starters", &m.Starters, now.Starters, exactly},
		{"reviewed_authors", &m.ReviewedAuthors, now.ReviewAuthors, strings.ToLower},
		{"readable_repositories", &m.Reads, reads, strings.ToLower},
	} {
		have := asWritten(*part.set, part.have, part.same)
		if known(*part.set) && !have.Equal(*part.set) {
			return fmt.Errorf("%s has %s = [%s] after the change. Someone may have changed it at the same moment: apply again", m.Repository.ValueString(), part.what, strings.Join(part.have, ", "))
		}
		*part.set = have
	}
	m.ID = types.StringValue(m.WorkspaceID.ValueString() + "/" + m.Repository.ValueString())
	return nil
}

func (r *githubRepositoryResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan githubRepositoryModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := plan.WorkspaceID.ValueString()
	defer r.d.lock(ws)()
	if no := r.add(ctx, ws, plan.Repository.ValueString()); no != nil {
		resp.Diagnostics.AddError(no.summary, no.detail)
		return
	}
	if err := r.settle(ctx, &plan, &resp.Diagnostics); err != nil {
		resp.Diagnostics.AddError("Couldn't set up "+plan.Repository.ValueString(), explain(err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *githubRepositoryResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan githubRepositoryModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	defer r.d.lock(plan.WorkspaceID.ValueString())()
	id := plan.ID
	if err := r.settle(ctx, &plan, &resp.Diagnostics); err != nil {
		resp.Diagnostics.AddError("Couldn't change "+plan.Repository.ValueString(), explain(err))
		return
	}
	plan.ID = id
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *githubRepositoryResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state githubRepositoryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws, repository := state.WorkspaceID.ValueString(), state.Repository.ValueString()
	gh, err := r.d.api.GetGitHub(ctx, ws)
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, func() { resp.State.RemoveResource(ctx) }, &resp.Diagnostics)
		return
	}
	if err == nil {
		if _, chosen := installation(gh, repository); !chosen {
			resp.State.RemoveResource(ctx)
			return
		}
		var now client.RepositoryStarters
		var reads []string
		now, reads, err = r.read(ctx, ws, repository)
		state.Starters = asWritten(state.Starters, now.Starters, exactly)
		state.ReviewedAuthors = asWritten(state.ReviewedAuthors, now.ReviewAuthors, strings.ToLower)
		state.Reads = asWritten(state.Reads, reads, strings.ToLower)
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read "+repository, explain(err))
		return
	}
	if state.Force.IsNull() {
		state.Force = types.BoolValue(false)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *githubRepositoryResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state githubRepositoryModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws, repository := state.WorkspaceID.ValueString(), state.Repository.ValueString()
	defer r.d.lock(ws)()
	failed := "Couldn't take " + repository + " out"
	gh, err := r.d.api.GetGitHub(ctx, ws)
	if client.IsNotFound(err) {
		r.lost(ctx, ws, req.Private, nil, &resp.Diagnostics)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(failed, explain(err))
		return
	}
	in, chosen := installation(gh, repository)
	if !chosen {
		return
	}
	loss, err := r.d.api.RemoveRepository(ctx, ws, in.ID, repository, state.Force.ValueBool())
	if err == nil && loss != nil {
		// The starters Terraform turned on go with it, as the plan says. The
		// rest is for a person to agree to.
		if why := beyond(*loss, strs(state.Starters)); why != "" {
			resp.Diagnostics.AddError(failed, "This would also "+why+". If that's what you want, set force = true, apply, and then destroy.")
			return
		}
		_, err = r.d.api.RemoveRepository(ctx, ws, in.ID, repository, true)
	}
	if err != nil {
		resp.Diagnostics.AddError(failed, explain(err))
	}
}

// beyond is what would go with the repository that its starters don't cover.
func beyond(loss client.RepositoryLoss, starters []string) string {
	var why []string
	if n := loss.OpenWork; n == 1 {
		why = append(why, "cancel a piece of Work that's still open")
	} else if n > 1 {
		why = append(why, fmt.Sprintf("cancel %d pieces of Work that are still open", n))
	}
	other := slices.Clone(loss.Other)
	for _, s := range loss.Starters {
		if !slices.Contains(starters, s) {
			other = append(other, s)
		}
	}
	if len(other) > 0 {
		why = append(why, "delete what else was set up for the repository ("+strings.Join(other, ", ")+")")
	}
	return strings.Join(why, ", and ")
}

func (r *githubRepositoryResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	ws, repository, ok := strings.Cut(req.ID, "/")
	if !ok || !uuidPattern.MatchString(ws) || !repositoryName.MatchString(repository) {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import a repository as <workspace_id>/<owner>/<name>, not %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), ws)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("repository"), repository)...)
}
