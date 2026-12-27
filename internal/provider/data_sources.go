package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

func configureDataSource(req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) *deps {
	d, err := depsFrom(req.ProviderData)
	if err != nil {
		resp.Diagnostics.AddError("Provider misconfigured", err.Error())
	}
	return d
}

var workspaceAttrs = map[string]string{
	"name":       "The workspace's name.",
	"status":     "`waitlisted`, `starting`, `ready`, `failed` or `stopping`.",
	"plan":       "Its billing plan.",
	"created_at": "When it was made (RFC 3339).",
}

// --- openconduit_workspace ---

type workspaceDataSource struct{ d *deps }

func newWorkspaceDataSource() datasource.DataSource { return &workspaceDataSource{} }

type workspaceDataModel struct {
	ID        types.String `tfsdk:"id"`
	Slug      types.String `tfsdk:"slug"`
	Name      types.String `tfsdk:"name"`
	Status    types.String `tfsdk:"status"`
	Plan      types.String `tfsdk:"plan"`
	CreatedAt types.String `tfsdk:"created_at"`
}

func (m *workspaceDataModel) set(w client.Workspace) {
	m.ID = types.StringValue(w.ID)
	m.Slug = types.StringValue(w.Slug)
	m.Name = types.StringValue(w.Name)
	m.Status = types.StringValue(w.Status)
	m.Plan = types.StringValue(w.Plan)
	m.CreatedAt = types.StringValue(w.CreatedAt)
}

var _ datasource.DataSourceWithConfigValidators = (*workspaceDataSource)(nil)

func (s *workspaceDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace"
}

func (s *workspaceDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id":   schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The workspace's id. Give this or `slug`."},
		"slug": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "The workspace's slug (its subdomain), or one it had before. Give this or `id`, which never changes."},
	}
	for k, v := range workspaceAttrs {
		attrs[k] = schema.StringAttribute{Computed: true, MarkdownDescription: v}
	}
	resp.Schema = schema.Schema{MarkdownDescription: "One workspace the credential can see, by id or slug.", Attributes: attrs}
}

func (s *workspaceDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("slug")),
	}
}

func (s *workspaceDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	s.d = configureDataSource(req, resp)
}

func (s *workspaceDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m workspaceDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !m.ID.IsNull() {
		w, err := s.d.api.GetWorkspace(ctx, m.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Couldn't read the workspace", explain(err))
			return
		}
		m.set(w)
	} else {
		list, err := s.d.api.ListWorkspaces(ctx)
		if err != nil {
			resp.Diagnostics.AddError("Couldn't list workspaces", explain(err))
			return
		}
		asked := m.Slug.ValueString()
		w, found := list.BySlug(asked)
		if !found {
			resp.Diagnostics.AddError("No such workspace", fmt.Sprintf("No workspace this credential can see has the slug %q.", asked))
			return
		}
		if w.Slug != asked {
			resp.Diagnostics.AddAttributeWarning(path.Root("slug"), "The workspace's slug has changed",
				fmt.Sprintf("%s is now %s. The old slug still finds it. Use the new one, or its id, %s, which never changes.", asked, w.Slug, w.ID))
		}
		m.set(w)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// --- openconduit_workspaces ---

type workspacesDataSource struct{ d *deps }

func newWorkspacesDataSource() datasource.DataSource { return &workspacesDataSource{} }

type workspacesModel struct {
	OrgID      types.String         `tfsdk:"org_id"`
	Workspaces []workspaceDataModel `tfsdk:"workspaces"`
}

func (s *workspacesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspaces"
}

func (s *workspacesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id":   schema.StringAttribute{Computed: true, MarkdownDescription: "The workspace's id."},
		"slug": schema.StringAttribute{Computed: true, MarkdownDescription: "Its slug."},
	}
	for k, v := range workspaceAttrs {
		attrs[k] = schema.StringAttribute{Computed: true, MarkdownDescription: v}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every workspace the credential can see, and its org.",
		Attributes: map[string]schema.Attribute{
			"org_id": schema.StringAttribute{Computed: true, MarkdownDescription: "The credential's org."},
			"workspaces": schema.ListNestedAttribute{
				Computed:     true,
				NestedObject: schema.NestedAttributeObject{Attributes: attrs},
			},
		},
	}
}

func (s *workspacesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	s.d = configureDataSource(req, resp)
}

func (s *workspacesDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	list, err := s.d.api.ListWorkspaces(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't list workspaces", explain(err))
		return
	}
	m := workspacesModel{OrgID: types.StringPointerValue(list.OrgID), Workspaces: []workspaceDataModel{}}
	for _, w := range list.Workspaces {
		var dm workspaceDataModel
		dm.set(w)
		m.Workspaces = append(m.Workspaces, dm)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// --- openconduit_workspace_config ---

type workspaceConfigDataSource struct{ d *deps }

func newWorkspaceConfigDataSource() datasource.DataSource { return &workspaceConfigDataSource{} }

type workspaceConfigModel struct {
	WorkspaceID types.String         `tfsdk:"workspace_id"`
	ConfigJSON  jsontypes.Normalized `tfsdk:"config_json"`
	Generation  types.String         `tfsdk:"generation"`
	Hash        types.String         `tfsdk:"hash"`
}

func (s *workspaceConfigDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_config"
}

func (s *workspaceConfigDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A workspace's running config, read-only: to look at what's there before importing scopes and connections, or to use a value from it. Secrets appear only as references.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": schema.StringAttribute{Required: true, MarkdownDescription: "The workspace's id."},
			"config_json":  schema.StringAttribute{Computed: true, CustomType: jsontypes.NormalizedType{}, MarkdownDescription: "The config as JSON (`jsondecode` it)."},
			"generation":   schema.StringAttribute{Computed: true, MarkdownDescription: "The running generation."},
			"hash":         schema.StringAttribute{Computed: true, MarkdownDescription: "The cell's hash of the config."},
		},
	}
}

func (s *workspaceConfigDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	s.d = configureDataSource(req, resp)
}

func (s *workspaceConfigDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m workspaceConfigModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cfg, err := s.d.api.GetConfig(ctx, m.WorkspaceID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace's config", explain(err))
		return
	}
	canon, err := client.Canonical(cfg.Document)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace's config", err.Error())
		return
	}
	m.ConfigJSON = jsontypes.NewNormalizedValue(canon)
	m.Generation = types.StringValue(cfg.Generation)
	m.Hash = types.StringValue(cfg.Hash)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
