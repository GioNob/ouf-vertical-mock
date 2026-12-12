package main

import (
	"encoding/json"
	"errors"
	"flag"

	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Consumer double, limited to the vocabulary in our synthetic vectors.
// No loader, URI transport or fallback for unrecognised constraints.
func resolveFixture(doc object) (object, error) {
	active := map[string]bool{}
	var walk func(object, int) (object, error)
	walk = func(raw object, depth int) (object, error) {
		if depth > 48 || raw == nil {
			return nil, errors.New("API_METADATA")
		}
		if ref, ok := raw["$ref"].(string); ok {
			if ref != "#" && !strings.HasPrefix(ref, "#/") {
				return nil, errors.New("API_REF_EXTERNAL")
			}
			if active[ref] {
				return nil, errors.New("API_REF_CYCLE")
			}
			for k := range raw {
				if k != "$ref" && k != "description" {
					return nil, errors.New("API_METADATA")
				}
			}
			active[ref] = true
			defer delete(active, ref)
			target := doc
			for _, token := range strings.Split(ref, "/")[1:] {
				target, _ = target[strings.NewReplacer("~1", "/", "~0", "~").Replace(token)].(object)
			}
			node, err := walk(target, depth+1)
			if err == nil && raw["description"] != nil {
				node["description"] = raw["description"]
			}
			return node, err
		}
		node := object{"description": "", "nullable": false}
		bounds := object{}
		for k, v := range raw {
			switch k {
			case "oneOf", "allOf", "anyOf", "not":
				return nil, errors.New("API_COMPOSITION_UNSUPPORTED")
			case "$defs":
			case "type":
				if types, ok := v.([]any); ok && len(types) == 2 && types[1] == "null" {
					node["type"], node["nullable"] = types[0], true
				} else {
					node["type"] = v
				}
			case "required", "description", "format", "enum", "minItems", "maxItems":
				node[k] = v
			case "minimum", "maximum", "minLength":
				bounds[k] = v
			case "properties":
				props := object{}
				for name, value := range v.(object) {
					sub, err := walk(value.(object), depth+1)
					if err != nil {
						return nil, err
					}
					props[name] = sub
				}
				node[k] = props
			case "items":
				sub, err := walk(v.(object), depth+1)
				if err != nil {
					return nil, err
				}
				node[k] = sub
			default:
				return nil, errors.New("API_METADATA")
			}
		}
		if node["type"] == "object" && node["required"] == nil {
			node["required"] = []any{}
		}
		if len(bounds) > 0 {
			node["constraints"] = bounds
		}
		return node, nil
	}
	return walk(doc, 0)
}

func schemaJSON(t *testing.T, path string) object {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v object
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSchemaProjection(t *testing.T) {
	for code, raw := range schemaJSON(t, "examples/schema-invalid.json") {
		if _, err := resolveFixture(raw.(object)["document"].(object)); err == nil || err.Error() != code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	var prior object
	var last string
	for _, profile := range []string{"v5", "v5-description"} {
		body := schemaJSON(t, "examples/schema-"+profile+".json")
		p := body["projection"].(object)
		doc, err := resolveFixture(p["document"].(object))
		if err != nil {
			t.Fatal(err)
		}
		p["document"] = doc
		h := "sha256:" + digest(object{"schemaVersion": body["schemaVersion"], "projection": p})
		t.Logf("VECTOR %s %s %s", profile, h, digest(body["fields"]))
		if digest(body["fields"]) != body["fieldsSha256"] || h == last {
			t.Fatal("pin mismatch")
		}
		delete(doc["properties"].(object)["nome"].(object), "description")
		if prior != nil && !reflect.DeepEqual(prior, body) {
			t.Fatal("difference outside description")
		}
		prior, last = body, h
	}
}

var corpusRoot = flag.String("schema-corpus", "", "read-only synthetic contract root")

func TestSchemaCorpus(t *testing.T) {
	if *corpusRoot == "" {
		t.Skip("use docs/check_schema.py for the reference corpus")
	}
	root := *corpusRoot
	manifest := schemaJSON(t, filepath.Join(root, "contratto-v2", "impronte.json"))
	if len(manifest) != 51 {
		t.Fatal("expected 51 pins")
	}
	for name, pin := range manifest {
		if !filepath.IsLocal(name) || "sha256:"+digest(schemaJSON(t, filepath.Join(root, "contratto-v2", name))) != pin {
			t.Fatal(name)
		}
	}
	for _, folder := range []string{"contratto", "contratto-v2"} {
		base := filepath.Join(root, folder)
		for _, sub := range []string{"", "casi-riferimento", "esempi"} {
			paths, err := filepath.Glob(filepath.Join(base, sub, "*.json"))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				raw := schemaJSON(t, path)
				rel, err := filepath.Rel(root, path)
				if err != nil {
					t.Fatal(err)
				}
				projected := "-"
				if model, ok := raw["model"].(object); ok && sub == "casi-riferimento" {
					source := model["source"].(object)
					if api, ok := raw["input"].(object)["api"].(object); ok {
						// Send the original declared document through the Go wire type.
						var key []string
						for _, k := range api["chiave"].([]any) {
							key = append(key, k.(string))
						}
						wire := schemaProjection{Operation: api["operazione"].(string), TypeName: api["tipo"].(string),
							Version: api["versione"].(string), Key: key, Document: api["documento"].(object)}
						l := schemaLab(t, "sportelli", "v5")
						l.cfg.SchemaFixture.projection = wire
						p := decode[object](t, l.request("GET", "/collections/sportelli/schema", "", "reader", 200))["projection"].(object)
						p["document"], err = resolveFixture(p["document"].(object))
						if err != nil || !reflect.DeepEqual(p, source["projection"]) {
							t.Fatalf("%s: resolved projection: %v", rel, err)
						}
						projected = "sha256:" + digest(object{"schemaVersion": source["schemaVersion"], "projection": p})
						if projected != source["schemaHash"] {
							t.Fatal(rel)
						}
					}
				} else if src, ok := raw["source"].(object); ok && src["projection"] != nil {
					projected = "sha256:" + digest(object{"schemaVersion": src["schemaVersion"], "projection": src["projection"]})
				}
				t.Logf("VECTOR %s sha256:%s %s", filepath.ToSlash(rel), digest(raw), projected)
			}
		}
	}
}
