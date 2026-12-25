package provider

import (
	"context"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// tfplugindocsVersion pins the generator behind docs/. Bump it together with a regenerated docs/ tree.
const tfplugindocsVersion = "v0.25.0"

var updateDocs = flag.Bool("update-docs", false, "rewrite docs/ from the provider schema instead of failing on drift")

// TestGeneratedDocsAreCurrent renders docs/ with the pinned tfplugindocs from
// the in-process provider schema (no Terraform or OpenTofu binary needed) and
// fails when the committed pages differ. Run `mise run provider:docs` to
// regenerate them.
func TestGeneratedDocsAreCurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the pinned tfplugindocs module; skipped with -short")
	}
	providerDir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// tfplugindocs writes into its provider dir, so render in a scratch copy.
	scratch := t.TempDir()
	for _, dir := range []string{"docs", "examples", "templates"} {
		if err := os.CopyFS(filepath.Join(scratch, dir), os.DirFS(filepath.Join(providerDir, dir))); err != nil {
			t.Fatalf("copy %s: %v", dir, err)
		}
	}
	schemaPath := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schemaPath, providerSchemaJSON(t), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run",
		"github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@"+tfplugindocsVersion,
		"generate", "--provider-dir", scratch, "--provider-name", "strataplane", "--providers-schema", schemaPath)
	cmd.Dir = scratch
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tfplugindocs %s generate: %v\n%s", tfplugindocsVersion, err, out)
	}

	generated := readTree(t, filepath.Join(scratch, "docs"))
	docsDir := filepath.Join(providerDir, "docs")
	if *updateDocs {
		if err := os.RemoveAll(docsDir); err != nil {
			t.Fatal(err)
		}
		for name, body := range generated {
			target := filepath.Join(docsDir, name)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}

	committed := readTree(t, docsDir)
	for name, body := range generated {
		if string(committed[name]) != string(body) {
			t.Errorf("docs/%s is stale", name)
		}
	}
	for name := range committed {
		if _, ok := generated[name]; !ok {
			t.Errorf("docs/%s is no longer generated", name)
		}
	}
	if t.Failed() {
		t.Log("regenerate with `mise run provider:docs` and commit the result")
	}
}

func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// providerSchemaJSON returns the provider schema in the
// `terraform providers schema -json` layout that tfplugindocs reads.
func providerSchemaJSON(t *testing.T) []byte {
	t.Helper()
	resp, err := providerserver.NewProtocol6(New("docs")())().GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, diag := range resp.Diagnostics {
		t.Fatalf("provider schema: %s: %s", diag.Summary, diag.Detail)
	}
	schemas := func(in map[string]*tfprotov6.Schema) map[string]any {
		out := map[string]any{}
		for name, schema := range in {
			out[name] = schemaJSON(schema)
		}
		return out
	}
	body, err := json.Marshal(map[string]any{
		"format_version": "1.0",
		"provider_schemas": map[string]any{
			"strataplane": map[string]any{
				"provider":            schemaJSON(resp.Provider),
				"resource_schemas":    schemas(resp.ResourceSchemas),
				"data_source_schemas": schemas(resp.DataSourceSchemas),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func schemaJSON(schema *tfprotov6.Schema) map[string]any {
	return map[string]any{"version": schema.Version, "block": blockJSON(schema.Block)}
}

func blockJSON(block *tfprotov6.SchemaBlock) map[string]any {
	out := map[string]any{
		"attributes":       attributesJSON(block.Attributes),
		"description":      block.Description,
		"description_kind": kindJSON(block.DescriptionKind),
		"deprecated":       block.Deprecated,
	}
	blocks := map[string]any{}
	for _, nested := range block.BlockTypes {
		blocks[nested.TypeName] = map[string]any{
			"nesting_mode": strings.ToLower(nested.Nesting.String()),
			"block":        blockJSON(nested.Block),
			"min_items":    nested.MinItems,
			"max_items":    nested.MaxItems,
		}
	}
	if len(blocks) > 0 {
		out["block_types"] = blocks
	}
	return out
}

func attributesJSON(attributes []*tfprotov6.SchemaAttribute) map[string]any {
	out := map[string]any{}
	for _, attr := range attributes {
		entry := map[string]any{
			"description":      attr.Description,
			"description_kind": kindJSON(attr.DescriptionKind),
			"required":         attr.Required,
			"optional":         attr.Optional,
			"computed":         attr.Computed,
			"sensitive":        attr.Sensitive,
			"deprecated":       attr.Deprecated,
			"write_only":       attr.WriteOnly,
		}
		if attr.NestedType != nil {
			entry["nested_type"] = map[string]any{
				"attributes":   attributesJSON(attr.NestedType.Attributes),
				"nesting_mode": strings.ToLower(attr.NestedType.Nesting.String()),
			}
		} else {
			entry["type"] = attr.Type
		}
		out[attr.Name] = entry
	}
	return out
}

func kindJSON(kind tfprotov6.StringKind) string {
	if kind == tfprotov6.StringKindMarkdown {
		return "markdown"
	}
	return "plain"
}
