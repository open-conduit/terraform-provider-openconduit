package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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

// A workspace's config is one document: platform settings (the secret
// store, backups, webhooks), which the platform owns, beside the team's
// scopes and connections. The provider never owns the whole document. Each
// scope or connection is a resource of its own, keyed in the document by its
// id or name; a change reads the running config, changes only that element,
// and applies it over the generation it read (If-Match), again from the top
// if someone applied in between. Everything else in the document, including
// scopes and connections Terraform doesn't manage, is left as it was.

// elementKind is a kind of element in the config's document.
type elementKind struct {
	// typeName is the resource's name after the provider's: "scope".
	typeName string
	// collection is the document's array: "scopes".
	collection string
	// keyField is the element's key in the document: "id".
	keyField string
	// keyAttr is the key's attribute: "scope_id".
	keyAttr string
	// noun names it in messages.
	noun        string
	description string
	keyDesc     string
	defDesc     string
}

var scopeKind = elementKind{
	typeName:   "scope",
	collection: "scopes",
	keyField:   "id",
	keyAttr:    "scope_id",
	noun:       "scope",
	description: "One scope in a workspace's config: its bindings (agents), routes, extensions, authorization and secret references. Terraform owns only the scopes it declares; " +
		"every other part of the config (platform settings, connections, scopes made in the dashboard or by starters) is left alone.\n\n" +
		"Making a scope that already exists is refused: import it instead (`<workspace_id>/<scope_id>`).",
	keyDesc: "The scope's id in the config. Changing it replaces the scope.",
	defDesc: "The scope as a JSON object (use `jsonencode`), without its `id`: what the daemon's config has for it, such as `name`, `bindings`, `routes`, `extensions`, `authorization` and `secret_refs`. " +
		"Reference secrets by name (`stored:<name>`), never by value.",
}

var connectionKind = elementKind{
	typeName:   "connection",
	collection: "connections",
	keyField:   "id",
	keyAttr:    "connection_id",
	noun:       "connection",
	description: "One connection (an integration) in a workspace's config. Terraform owns only the connections it declares; the rest of the config is left alone.\n\n" +
		"The GitHub App's, Slack's and Email's connections are the platform's own, which it updates with each release: set those up with `openconduit_github_repository`, `openconduit_slack` and `openconduit_email`, and leave them out here. " +
		"Making a connection that already exists is refused: import it instead (`<workspace_id>/<connection_id>`).",
	keyDesc: "The connection's id in the config. Changing it replaces the connection.",
	defDesc: "The connection as a JSON object (use `jsonencode`), without its `id`: its `type`, `config` and `secret_refs`. Reference secrets by name (`stored:<name>`), never by value.",
}

const privateRemoteKey = "remote"

type elementResource struct {
	kind elementKind
	d    *deps
}

func newConnectionResource() resource.Resource { return &elementResource{kind: connectionKind} }

var (
	_ resource.ResourceWithImportState    = (*elementResource)(nil)
	_ resource.ResourceWithConfigure      = (*elementResource)(nil)
	_ resource.ResourceWithValidateConfig = (*elementResource)(nil)
)

func (r *elementResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.kind.typeName
}

func (r *elementResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: r.kind.description,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: fmt.Sprintf("`<workspace_id>/<%s>`.", r.kind.keyAttr),
			},
			"workspace_id": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				MarkdownDescription: "The workspace's id. Changing it replaces the " + r.kind.noun + ".",
				Validators:          []validator.String{stringvalidator.RegexMatches(uuidPattern, "must be a workspace id (a UUID)")},
			},
			r.kind.keyAttr: schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				MarkdownDescription: r.kind.keyDesc,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"definition": schema.StringAttribute{
				Required:            true,
				CustomType:          jsontypes.NormalizedType{},
				MarkdownDescription: r.kind.defDesc,
			},
		},
	}
}

func (r *elementResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	d, err := depsFrom(req.ProviderData)
	if err != nil {
		resp.Diagnostics.AddError("Provider misconfigured", err.Error())
	}
	r.d = d
}

func (r *elementResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var def jsontypes.Normalized
	var key types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("definition"), &def)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(r.kind.keyAttr), &key)...)
	if resp.Diagnostics.HasError() || def.IsNull() || def.IsUnknown() {
		return
	}
	if _, err := r.element(def.ValueString(), key.ValueString(), !key.IsUnknown() && !key.IsNull()); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid "+r.kind.noun+" definition", err.Error())
	}
}

// checkPlan has the workspace say what it would refuse the definition for, on
// the whole config as it is now with this in it.
func (r *elementResource) checkPlan(ctx context.Context, req resource.ModifyPlanRequest, diags *diag.Diagnostics) {
	var wsID, key types.String
	var def, was jsontypes.Normalized
	req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &wsID)
	req.Plan.GetAttribute(ctx, path.Root(r.kind.keyAttr), &key)
	req.Plan.GetAttribute(ctx, path.Root("definition"), &def)
	if !req.State.Raw.IsNull() {
		req.State.GetAttribute(ctx, path.Root("definition"), &was)
	}
	if !known(wsID) || !known(key) || !known(def) {
		return
	}
	if same, _ := def.StringSemanticEquals(ctx, was); same && known(was) {
		return
	}
	el, err := r.element(def.ValueString(), key.ValueString(), true)
	if err != nil {
		return // ValidateConfig has said so.
	}
	// What can't be asked now, applying asks again.
	cfg, err := r.d.api.GetConfig(ctx, wsID.ValueString())
	if err != nil {
		tflog.Info(ctx, "couldn't read the config to check the "+r.kind.noun+" against", map[string]any{"workspace_id": wsID.ValueString()})
		return
	}
	i, list, err := r.find(cfg.Document, key.ValueString())
	if err != nil {
		return
	}
	if i < 0 {
		i, list = len(list), append(list, el)
	} else {
		list[i] = el
	}
	cfg.Document[r.kind.collection] = list
	found, err := r.d.api.CheckConfig(ctx, wsID.ValueString(), cfg.Document)
	if err != nil {
		tflog.Info(ctx, "couldn't check the "+r.kind.noun, map[string]any{"workspace_id": wsID.ValueString()})
		return
	}
	making := false
	r.d.plans(wsID, func(p *planned) {
		for name := range p.scopes {
			making = making || !inDocument(cfg.Document, "scopes", name)
		}
		for name := range p.connections {
			making = making || !inDocument(cfg.Document, "connections", name)
		}
	})
	own := fmt.Sprintf("%s/%d", r.kind.collection, i)
	for _, d := range found {
		where := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(d.Path, "/"), own), "/")
		said := d.Message
		if where != "" {
			said = where + ": " + said
		}
		if making && d.Code == "unknown_reference" {
			// The same plan may be about to make what it names.
			diags.AddAttributeWarning(path.Root("definition"), "The "+r.kind.noun+" names something that isn't there yet", said)
			continue
		}
		diags.AddAttributeError(path.Root("definition"), "The workspace would refuse this "+r.kind.noun, said)
	}
}

func inDocument(doc map[string]any, collection, id string) bool {
	list, _ := doc[collection].([]any)
	return slices.ContainsFunc(list, func(el any) bool {
		m, _ := el.(map[string]any)
		return m["id"] == id
	})
}

// element is the definition as the document's element, with its key.
func (r *elementResource) element(definition, key string, checkKey bool) (map[string]any, error) {
	obj, err := client.DecodeObject([]byte(definition))
	if err != nil {
		return nil, fmt.Errorf("definition must be a JSON object (use jsonencode): %v", err)
	}
	if v, ok := obj[r.kind.keyField]; ok && checkKey {
		if s, _ := v.(string); s != key {
			return nil, fmt.Errorf("definition has %q %v, but %s is %q: leave %q out of the definition", r.kind.keyField, v, r.kind.keyAttr, key, r.kind.keyField)
		}
	}
	obj[r.kind.keyField] = key
	return obj, nil
}

// find is the index of the element with this key in the document, or -1.
func (r *elementResource) find(doc map[string]any, key string) (int, []any, error) {
	raw, ok := doc[r.kind.collection]
	if !ok || raw == nil {
		return -1, nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return -1, nil, fmt.Errorf("the config's %q isn't a list", r.kind.collection)
	}
	for i, el := range list {
		m, ok := el.(map[string]any)
		if !ok {
			continue
		}
		if k, _ := m[r.kind.keyField].(string); k == key {
			return i, list, nil
		}
	}
	return -1, list, nil
}

// remote is an element as read back: its canonical JSON without its key,
// and that JSON's digest.
func (r *elementResource) remote(el any) (string, string, error) {
	m, ok := el.(map[string]any)
	if !ok {
		return "", "", fmt.Errorf("the config's %s isn't an object", r.kind.noun)
	}
	copied := make(map[string]any, len(m))
	for k, v := range m {
		if k != r.kind.keyField {
			copied[k] = v
		}
	}
	canon, err := client.Canonical(copied)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(canon))
	return canon, hex.EncodeToString(sum[:]), nil
}

// change reads the running config, lets `edit` change it, and applies it
// over the generation it read, from the top again on a 412. `edit` returns
// nil to change nothing; `retry` tells it an apply of ours whose answer was
// lost (and whose retry met a 412) may be in what it reads. It answers the config as it runs afterwards.
func (r *elementResource) change(ctx context.Context, workspaceID string, edit func(doc map[string]any, retry bool) (map[string]any, error)) (client.WorkspaceConfig, error) {
	unlock := r.d.lock(workspaceID)
	defer unlock()
	const attempts = 5
	// mayHaveLanded: the last apply met a 412 on a retry, so its first
	// attempt may have applied and lost its answer. A genuine 412 (someone
	// else applied first) isn't.
	mayHaveLanded := false
	for attempt := 1; ; attempt++ {
		cfg, err := r.d.api.GetConfig(ctx, workspaceID)
		if err != nil {
			return cfg, err
		}
		next, err := edit(cfg.Document, mayHaveLanded)
		if err != nil || next == nil {
			return cfg, err
		}
		_, err = r.d.api.ApplyConfig(ctx, workspaceID, next, cfg.Generation, "")
		var apiErr *client.Error
		mayHaveLanded = errors.As(err, &apiErr) && apiErr.Retried
		if client.IsConflict(err) && attempt < attempts {
			tflog.Info(ctx, "the config changed while applying: reading it again", map[string]any{"workspace_id": workspaceID, "attempt": attempt})
			continue
		}
		if err != nil {
			return cfg, err
		}
		return r.d.api.GetConfig(ctx, workspaceID)
	}
}

func (r *elementResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var wsID, key types.String
	var def jsontypes.Normalized
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &wsID)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root(r.kind.keyAttr), &key)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("definition"), &def)...)
	if resp.Diagnostics.HasError() {
		return
	}
	el, err := r.element(def.ValueString(), key.ValueString(), true)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid "+r.kind.noun+" definition", err.Error())
		return
	}
	cfg, err := r.change(ctx, wsID.ValueString(), func(doc map[string]any, retry bool) (map[string]any, error) {
		i, list, err := r.find(doc, key.ValueString())
		if err != nil {
			return nil, err
		}
		if i >= 0 && retry {
			// Made by our own earlier attempt, whose answer was lost.
			list[i] = el
			doc[r.kind.collection] = list
			return doc, nil
		}
		if i >= 0 {
			return nil, fmt.Errorf("workspace %s already has %s %q. Terraform doesn't take over a %s it didn't make: import it (terraform import <address> %s/%s), or choose another %s",
				wsID.ValueString(), r.kind.noun, key.ValueString(), r.kind.noun, wsID.ValueString(), key.ValueString(), r.kind.keyAttr)
		}
		doc[r.kind.collection] = append(list, el)
		return doc, nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Couldn't create the "+r.kind.noun, explain(err))
		return
	}
	r.saveAfterApply(ctx, cfg, wsID.ValueString(), key.ValueString(), def, &resp.State, resp.Private, &resp.Diagnostics)
	resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
}

func (r *elementResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var wsID, key types.String
	var def jsontypes.Normalized
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("workspace_id"), &wsID)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root(r.kind.keyAttr), &key)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("definition"), &def)...)
	if resp.Diagnostics.HasError() {
		return
	}
	el, err := r.element(def.ValueString(), key.ValueString(), true)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("definition"), "Invalid "+r.kind.noun+" definition", err.Error())
		return
	}
	cfg, err := r.change(ctx, wsID.ValueString(), func(doc map[string]any, _ bool) (map[string]any, error) {
		i, list, err := r.find(doc, key.ValueString())
		if err != nil {
			return nil, err
		}
		if i < 0 {
			list = append(list, el)
		} else {
			list[i] = el
		}
		doc[r.kind.collection] = list
		return doc, nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Couldn't update the "+r.kind.noun, explain(err))
		return
	}
	r.saveAfterApply(ctx, cfg, wsID.ValueString(), key.ValueString(), def, &resp.State, resp.Private, &resp.Diagnostics)
}

func (r *elementResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var wsID, key types.String
	var def jsontypes.Normalized
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &wsID)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(r.kind.keyAttr), &key)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("definition"), &def)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cfg, err := r.d.api.GetConfig(ctx, wsID.ValueString())
	if client.IsNotFound(err) {
		if gerr := confirmGone(ctx, r.d, recordedOrg(ctx, req.Private), "workspace "+wsID.ValueString()); gerr != nil {
			resp.Diagnostics.AddError("Workspace not found with this credential", gerr.Error())
			return
		}
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace's config", explain(err))
		return
	}
	i, list, err := r.find(cfg.Document, key.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace's config", err.Error())
		return
	}
	if i < 0 {
		tflog.Info(ctx, r.kind.noun+" removed outside Terraform: dropping it from state", map[string]any{"workspace_id": wsID.ValueString(), "key": key.ValueString()})
		resp.State.RemoveResource(ctx)
		return
	}
	canon, digest, err := r.remote(list[i])
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the "+r.kind.noun, err.Error())
		return
	}
	last, _ := req.Private.GetKey(ctx, privateRemoteKey)
	if def.IsNull() || string(last) != quote(digest) {
		// Changed outside Terraform (the dashboard, a starter, another
		// tool), or imported: the state takes what runs, so the plan shows
		// the difference and apply puts the definition back.
		def = jsontypes.NewNormalizedValue(canon)
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, privateRemoteKey, []byte(quote(digest)))...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), wsID.ValueString()+"/"+key.ValueString())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("definition"), def)...)
	if recordedOrg(ctx, req.Private) == "" {
		resp.Diagnostics.Append(recordOrg(ctx, r.d, resp.Private)...)
	}
}

func (r *elementResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var wsID, key types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("workspace_id"), &wsID)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(r.kind.keyAttr), &key)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.change(ctx, wsID.ValueString(), func(doc map[string]any, _ bool) (map[string]any, error) {
		i, list, err := r.find(doc, key.ValueString())
		if err != nil || i < 0 {
			return nil, err
		}
		doc[r.kind.collection] = append(list[:i:i], list[i+1:]...)
		return doc, nil
	})
	if client.IsNotFound(err) {
		if gerr := confirmGone(ctx, r.d, recordedOrg(ctx, req.Private), "workspace "+wsID.ValueString()); gerr != nil {
			resp.Diagnostics.AddError("Workspace not found with this credential", gerr.Error())
		}
		return
	}
	if err != nil {
		hint := ""
		if client.HasCode(err, "scope_in_use") {
			hint = " The scope has Work that hasn't ended: cancel or finish it, then destroy again."
		}
		resp.Diagnostics.AddError("Couldn't remove the "+r.kind.noun, explain(err)+hint)
	}
}

func (r *elementResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	wsID, key, ok := strings.Cut(req.ID, "/")
	if !ok || !uuidPattern.MatchString(wsID) || key == "" {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import a %s as <workspace_id>/<%s>, not %q.", r.kind.noun, r.kind.keyAttr, req.ID))
		return
	}
	cfg, err := r.d.api.GetConfig(ctx, wsID)
	if err != nil {
		resp.Diagnostics.AddError("Couldn't read the workspace's config", explain(err))
		return
	}
	if i, _, ferr := r.find(cfg.Document, key); ferr != nil || i < 0 {
		resp.Diagnostics.AddError("No such "+r.kind.noun, fmt.Sprintf("Workspace %s has no %s %q.", wsID, r.kind.noun, key))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), wsID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(r.kind.keyAttr), key)...)
}

type stateSetter interface {
	SetAttribute(ctx context.Context, p path.Path, val any) diag.Diagnostics
}

func (r *elementResource) saveAfterApply(ctx context.Context, cfg client.WorkspaceConfig, wsID, key string, def jsontypes.Normalized, state stateSetter, private privateSetter, diags *diag.Diagnostics) {
	i, list, err := r.find(cfg.Document, key)
	if err != nil || i < 0 {
		diags.AddError("The "+r.kind.noun+" isn't in the config after applying",
			fmt.Sprintf("Workspace %s applied the config, but reading it back has no %s %q. Someone may have changed it at the same moment: run plan again.", wsID, r.kind.noun, key))
		return
	}
	_, digest, err := r.remote(list[i])
	if err != nil {
		diags.AddError("Couldn't read the "+r.kind.noun+" back", err.Error())
		return
	}
	diags.Append(private.SetKey(ctx, privateRemoteKey, []byte(quote(digest)))...)
	diags.Append(state.SetAttribute(ctx, path.Root("id"), wsID+"/"+key)...)
	diags.Append(state.SetAttribute(ctx, path.Root("workspace_id"), wsID)...)
	diags.Append(state.SetAttribute(ctx, path.Root(r.kind.keyAttr), key)...)
	diags.Append(state.SetAttribute(ctx, path.Root("definition"), def)...)
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
