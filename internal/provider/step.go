package provider

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// The dashboard's own steps, as resources. Each calls the route the
// dashboard calls, and holds what a person chooses there. The platform writes
// the scopes, connections and images behind it, and goes on updating them, so
// none of that is ever in a plan.
//
//   - A step that's done already is taken over, not refused: what it holds are
//     settings, which can be read back, so there's nothing to lose or import.
//   - What the configuration leaves out stays as it is.
//   - One that fails part way isn't saved, so Terraform doesn't taint it and
//     undo it. The next apply takes over what was done, and does the rest.

// leftOut ends the description of every setting that may be left out.
const leftOut = " Left out, it stays as it is."

// step is what these resources share.
type step struct{ d *deps }

func (s *step) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	d, err := depsFrom(req.ProviderData)
	if err != nil {
		resp.Diagnostics.AddError("Provider misconfigured", err.Error())
	}
	s.d = d
}

func workspaceIDAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Required:            true,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
		MarkdownDescription: "The workspace's id. Changing it undoes this in the one and does it in the other.",
		Validators:          []validator.String{stringvalidator.RegexMatches(uuidPattern, "must be a workspace id (a UUID)")},
	}
}

func idAttribute(what string) schema.StringAttribute {
	return schema.StringAttribute{
		Computed:            true,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		MarkdownDescription: what,
	}
}

func boolSetting(description string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional: true, Computed: true,
		PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
		MarkdownDescription: description + leftOut,
	}
}

func setSetting(description string, each ...validator.String) schema.SetAttribute {
	a := schema.SetAttribute{
		ElementType: types.StringType,
		Optional:    true, Computed: true,
		PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
		MarkdownDescription: description + " An empty list is none." + leftOut,
	}
	if len(each) > 0 {
		a.Validators = []validator.Set{setvalidator.ValueStringsAre(each...)}
	}
	return a
}

// known is whether the configuration, or the state before, says a value.
func known(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// strs is a set's strings, in order.
func strs(s types.Set) []string {
	out := []string{}
	for _, e := range s.Elements() {
		if v, ok := e.(types.String); ok {
			out = append(out, v.ValueString())
		}
	}
	slices.Sort(out)
	return out
}

func setOf(list []string) types.Set {
	els := make([]attr.Value, 0, len(list))
	for _, v := range list {
		els = append(els, types.StringValue(v))
	}
	return types.SetValueMust(types.StringType, els)
}

// difference is what to add to `have`, and take out of it, for `want`. Each is
// compared by `same`, which gives two spellings of one thing the same text.
func difference(want, have []string, same func(string) string) client.Change {
	in := func(list []string, v string) bool {
		return slices.ContainsFunc(list, func(x string) bool { return same(x) == same(v) })
	}
	c := client.Change{Add: []string{}, Remove: []string{}}
	for _, v := range want {
		if !in(have, v) {
			c.Add = append(c.Add, v)
		}
	}
	for _, v := range have {
		if !in(want, v) {
			c.Remove = append(c.Remove, v)
		}
	}
	return c
}

// asWritten is what the API has, as `written` spells it where the two are the
// same: a name in capitals is no change.
func asWritten(written types.Set, have []string, same func(string) string) types.Set {
	if known(written) && difference(strs(written), have, same).Empty() {
		return written
	}
	return setOf(have)
}

// exactly is for what is one thing only when it's spelled the same.
func exactly(s string) string { return s }

// lost handles a read that found no workspace: it's dropped from state when
// the workspace has gone, and an error when the credential is another org's.
func (s *step) lost(ctx context.Context, wsID string, private privateGetter, drop func(), diags *diag.Diagnostics) {
	if err := confirmGone(ctx, s.d, recordedOrg(ctx, private), "workspace "+wsID); err != nil {
		diags.AddError("Workspace not found with this credential", err.Error())
		return
	}
	if drop != nil {
		drop()
	}
}

// importWorkspace imports a resource there's one of in a workspace.
func importWorkspace(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !uuidPattern.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import it by the workspace's id, not %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), req.ID)...)
}
