package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

var (
	uuidRegex       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	slugRegex       = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	secretNameRegex = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

func configureClient(providerData any, diags *diag.Diagnostics) *client.Client {
	if providerData == nil {
		return nil
	}
	c, ok := providerData.(*client.Client)
	if !ok {
		diags.AddError("Unexpected provider data type", fmt.Sprintf("Expected *client.Client, got %T.", providerData))
		return nil
	}
	return c
}

func stringListToSlice(ctx context.Context, list types.List, diags *diag.Diagnostics) []string {
	if list.IsNull() || list.IsUnknown() {
		return []string{}
	}
	var out []string
	diags.Append(list.ElementsAs(ctx, &out, false)...)
	if out == nil {
		return []string{}
	}
	return out
}

func sliceToStringList(ctx context.Context, items []string, diags *diag.Diagnostics) types.List {
	if items == nil {
		items = []string{}
	}
	val, d := types.ListValueFrom(ctx, types.StringType, items)
	diags.Append(d...)
	return val
}

func stringSetToSlice(ctx context.Context, set types.Set, diags *diag.Diagnostics) []string {
	if set.IsNull() || set.IsUnknown() {
		return nil
	}
	var out []string
	diags.Append(set.ElementsAs(ctx, &out, false)...)
	return out
}

func sliceToStringSet(ctx context.Context, items []string, diags *diag.Diagnostics) types.Set {
	if len(items) == 0 {
		return types.SetNull(types.StringType)
	}
	val, d := types.SetValueFrom(ctx, types.StringType, items)
	diags.Append(d...)
	return val
}

func stringMapToGo(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string]string {
	if m.IsNull() || m.IsUnknown() {
		return map[string]string{}
	}
	var out map[string]string
	diags.Append(m.ElementsAs(ctx, &out, false)...)
	if out == nil {
		return map[string]string{}
	}
	return out
}

func goMapToStringMap(ctx context.Context, m map[string]string, diags *diag.Diagnostics) types.Map {
	if m == nil {
		m = map[string]string{}
	}
	val, d := types.MapValueFrom(ctx, types.StringType, m)
	diags.Append(d...)
	return val
}

func optionalStringPtr(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	s := v.ValueString()
	if s == "" {
		return nil
	}
	return &s
}

func stringPtrToValue(p *string) types.String {
	if p == nil || *p == "" {
		return types.StringNull()
	}
	return types.StringValue(*p)
}

func optionalInt32Ptr(v types.Int64) *int32 {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	x := int32(v.ValueInt64())
	return &x
}

func int32PtrToInt64Value(p *int32) types.Int64 {
	if p == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*p))
}

func optionalInt64Ptr(v types.Int64) *int64 {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	x := v.ValueInt64()
	return &x
}

func int64PtrToValue(p *int64) types.Int64 {
	if p == nil {
		return types.Int64Null()
	}
	return types.Int64Value(*p)
}

func optionalBoolPtr(v types.Bool) *bool {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	x := v.ValueBool()
	return &x
}

func splitPair(raw, format string) (string, string, error) {
	a, b, ok := strings.Cut(raw, "/")
	if !ok || a == "" || b == "" {
		return "", "", fmt.Errorf("expected import ID in %s format, got %q", format, raw)
	}
	return a, b, nil
}

// canonicalJSON parses and re-marshals JSON with deterministically sorted keys
// so semantically identical JSON produces no spurious diffs.
func canonicalJSON(raw []byte) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "{}", nil
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func preserveJSONIfEqual(prior types.String, raw []byte) types.String {
	canon, err := canonicalJSON(raw)
	if err != nil {
		return types.StringValue(strings.TrimSpace(string(raw)))
	}
	if !prior.IsNull() && !prior.IsUnknown() {
		if priorCanon, perr := canonicalJSON([]byte(prior.ValueString())); perr == nil && priorCanon == canon {
			return prior
		}
	}
	return types.StringValue(canon)
}

// ---------------------------------------------------------------------------
// Plan-time string validators
// ---------------------------------------------------------------------------

type rfc3339Validator struct{}

func (v rfc3339Validator) Description(_ context.Context) string {
	return "value must be an RFC 3339 timestamp"
}

func (v rfc3339Validator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v rfc3339Validator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := time.Parse(time.RFC3339, req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid RFC 3339 timestamp", fmt.Sprintf("Value %q must be a valid RFC 3339 timestamp: %v", req.ConfigValue.ValueString(), err))
	}
}

type cidrValidator struct{}

func (v cidrValidator) Description(_ context.Context) string {
	return "value must be a valid IPv4 or IPv6 CIDR block"
}

func (v cidrValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v cidrValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, _, err := net.ParseCIDR(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid CIDR", fmt.Sprintf("Value %q must be a valid CIDR block: %v", req.ConfigValue.ValueString(), err))
	}
}

type jsonObjectValidator struct{}

func (v jsonObjectValidator) Description(_ context.Context) string {
	return "value must be a valid JSON object"
}

func (v jsonObjectValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v jsonObjectValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(req.ConfigValue.ValueString()), &m); err != nil || m == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid JSON object", fmt.Sprintf("Value must be a valid JSON object: %v", err))
	}
}

type jsonArrayValidator struct{}

func (v jsonArrayValidator) Description(_ context.Context) string {
	return "value must be a valid JSON array"
}

func (v jsonArrayValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v jsonArrayValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var arr []any
	if err := json.Unmarshal([]byte(req.ConfigValue.ValueString()), &arr); err != nil || arr == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid JSON array", fmt.Sprintf("Value must be a valid JSON array: %v", err))
	}
}

type httpURLValidator struct{}

func (v httpURLValidator) Description(_ context.Context) string {
	return "value must be an http(s) URL"
}

func (v httpURLValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v httpURLValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	u, err := url.Parse(req.ConfigValue.ValueString())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid URL", fmt.Sprintf("Value %q must be a valid http(s) URL.", req.ConfigValue.ValueString()))
	}
}
