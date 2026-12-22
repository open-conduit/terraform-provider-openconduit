package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// privateOrgKey holds, in a resource's private state, the org it was made or
// imported under.
const privateOrgKey = "org"

type privateGetter interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

type privateSetter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

func recordedOrg(ctx context.Context, p privateGetter) string {
	if p == nil {
		return ""
	}
	b, _ := p.GetKey(ctx, privateOrgKey)
	if len(b) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return ""
	}
	return s
}

func recordOrg(ctx context.Context, d *deps, p privateSetter) diag.Diagnostics {
	org, err := d.api.OrgID(ctx)
	if err != nil || org == "" {
		return nil
	}
	b, _ := json.Marshal(org)
	return p.SetKey(ctx, privateOrgKey, b)
}

// confirmGone decides what a 404 means for something in state. The API
// answers 404 alike for "deleted" and "not yours", so a credential for
// another org would otherwise make Terraform think everything is gone and
// plan to make it all again. A 404 counts as deleted only when the
// credential belongs to the org the resource was managed under.
func confirmGone(ctx context.Context, d *deps, org, what string) error {
	if org == "" {
		return nil
	}
	current, err := d.api.OrgID(ctx)
	if err != nil {
		return fmt.Errorf("%s answered 404, and the credential's org couldn't be read to tell whether it was deleted: %w", what, err)
	}
	if current != org {
		return fmt.Errorf("%s answered 404 to a credential for org %q, but it was managed under org %q. Refusing to treat it as deleted: check OC_API_TOKEN is the right org's credential", what, current, org)
	}
	return nil
}
