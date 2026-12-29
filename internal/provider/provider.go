// Package provider is the Open Conduit Cloud Terraform provider, on
// the Terraform Plugin Framework and the public API, v1.
package provider

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// The environment the provider reads, shared with the CLI.
const (
	EnvEndpoint   = "OC_API_URL"
	EnvToken      = "OC_API_TOKEN"
	EnvTrust      = "OC_OIDC_TRUST"
	EnvMaxRetries = "OC_API_MAX_RETRIES"
	// What GitHub Actions gives a job with `id-token: write`.
	envIDTokenURL   = "ACTIONS_ID_TOKEN_REQUEST_URL"
	envIDTokenToken = "ACTIONS_ID_TOKEN_REQUEST_TOKEN"
)

// New makes the provider; version is the release's.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &ocProvider{version: version}
	}
}

// tuning is what tests change: how often to poll, and how to wait between
// retries.
type tuning struct {
	poll  time.Duration
	sleep func(ctx context.Context, d time.Duration) error
}

type ocProvider struct {
	version string
	tuning  tuning
}

type providerModel struct {
	Endpoint   types.String `tfsdk:"endpoint"`
	Token      types.String `tfsdk:"token"`
	OIDCTrust  types.String `tfsdk:"oidc_trust"`
	MaxRetries types.Int64  `tfsdk:"max_retries"`
}

// deps is what each resource and data source is configured with.
type deps struct {
	api *client.Client
	// locks serialises config changes per workspace within one run, so
	// scopes and connections in the same workspace don't race each other
	// for the generation.
	locks *sync.Map
	// workspaces guards taken, the workspaces this run's resources have.
	workspaces *sync.Mutex
	taken      map[string]bool
	// planned is what this run's plan has so far for each workspace, by id.
	planned map[string]*planned
	// poll is how often a workspace's status is read while waiting.
	poll time.Duration
}

func (d *deps) lock(workspaceID string) func() {
	m, _ := d.locks.LoadOrStore(workspaceID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (p *ocProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "openconduit"
	resp.Version = p.version
}

func (p *ocProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Set up Open Conduit Cloud workspaces as code: the repositories their agents work on, Slack, Email and Claude, and agents of your own.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The API's base URL. Defaults to `$" + EnvEndpoint + "`, then `" + client.DefaultEndpoint + "`. Must be https, except to a loopback address.",
			},
			"token": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "A machine credential (`occ_…`), issued by an owner or admin of the org. Prefer `$" + EnvToken + "` to writing it here.",
			},
			"oidc_trust": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "In GitHub Actions, a CI trust's id: the job's own identity is traded for a credential that lasts minutes, so it needs no token. Defaults to `$" + EnvTrust + "`, used when there's no token. The job needs `permissions: id-token: write`.",
			},
			"max_retries": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: fmt.Sprintf("How many times a call the API says to retry (429, 502, 503, 504, or no answer) is tried again. Defaults to `$%s`, then %d.", EnvMaxRetries, client.DefaultMaxRetries),
			},
		},
	}
}

func (p *ocProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for attr, v := range map[string]types.String{"endpoint": m.Endpoint, "token": m.Token, "oidc_trust": m.OIDCTrust} {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(attr), "Unknown provider "+attr,
				"The provider's "+attr+" must be known when Terraform plans. Set it from a variable or the environment, not from a resource made in the same run.")
		}
	}
	if m.MaxRetries.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("max_retries"), "Unknown max_retries", "max_retries must be known when Terraform plans.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := firstOf(m.Endpoint.ValueString(), os.Getenv(EnvEndpoint), client.DefaultEndpoint)
	// What's written in the configuration wins over the environment.
	token, trust := m.Token.ValueString(), m.OIDCTrust.ValueString()
	if token != "" && trust != "" {
		resp.Diagnostics.AddAttributeError(path.Root("oidc_trust"), "Two credentials", "Set token or oidc_trust, not both.")
		return
	}
	if token == "" && trust == "" {
		token = os.Getenv(EnvToken)
	}
	if token == "" && trust == "" {
		trust = os.Getenv(EnvTrust)
	}
	if token == "" && trust == "" {
		resp.Diagnostics.AddAttributeError(path.Root("token"), "No Open Conduit credential",
			"Set "+EnvToken+" to a machine credential (occ_…), or in GitHub Actions "+EnvTrust+" to a CI trust's id. An owner or admin of the org makes either on the dashboard's API credentials page.")
		return
	}
	var identity *client.Identity
	if trust != "" {
		var err error
		identity, err = client.NewIdentity(trust, os.Getenv(envIDTokenURL), os.Getenv(envIDTokenToken))
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("oidc_trust"), "Can't use the CI trust", err.Error())
			return
		}
	}
	retries := client.DefaultMaxRetries
	if !m.MaxRetries.IsNull() {
		retries = int(m.MaxRetries.ValueInt64())
	} else if env := os.Getenv(EnvMaxRetries); env != "" {
		n, err := strconv.Atoi(env)
		if err != nil {
			resp.Diagnostics.AddError("Invalid "+EnvMaxRetries, EnvMaxRetries+" must be a whole number.")
			return
		}
		retries = n
	}

	api, err := client.New(client.Config{
		Endpoint:   endpoint,
		Token:      token,
		Identity:   identity,
		MaxRetries: retries,
		UserAgent:  fmt.Sprintf("terraform-provider-openconduit/%s (terraform %s)", p.version, req.TerraformVersion),
		Sleep:      p.tuning.sleep,
	})
	if err != nil {
		resp.Diagnostics.AddError("Invalid provider configuration", err.Error())
		return
	}
	d := &deps{api: api, locks: &sync.Map{}, workspaces: &sync.Mutex{}, taken: map[string]bool{}, planned: map[string]*planned{}, poll: p.tuning.poll}
	if d.poll == 0 {
		d.poll = 5 * time.Second
	}
	resp.ResourceData = d
	resp.DataSourceData = d
}

func (p *ocProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newWorkspaceResource,
		newClaudeCodeResource,
		newGitHubRepositoryResource,
		newGitHubResource,
		newSlackResource,
		newEmailResource,
		newScopeResource,
		newConnectionResource,
		newSecretResource,
	}
}

func (p *ocProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newWorkspaceDataSource,
		newWorkspacesDataSource,
		newWorkspaceConfigDataSource,
	}
}

func firstOf(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// depsFrom is the provider's data, from a Configure request.
func depsFrom(data any) (*deps, error) {
	if data == nil {
		return nil, nil
	}
	d, ok := data.(*deps)
	if !ok {
		return nil, fmt.Errorf("unexpected provider data %T", data)
	}
	return d, nil
}
