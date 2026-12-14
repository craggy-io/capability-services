package registry

import (
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
)

// ExtractArtifactPaths walks s and returns every field path whose JSON Schema
// string (or array-of-string items) carries Format == ArtifactIDFormat.
// Array traversal segments are suffixed with "[]" (e.g. "items[]", "a.b[]").
func ExtractArtifactPaths(s *jsonschema.Schema) []string {
	if s == nil {
		return nil
	}
	var out []string
	extractSchemaPaths(s, "", map[*jsonschema.Schema]bool{}, &out)
	return dedupeStrings(out)
}

func extractSchemaPaths(s *jsonschema.Schema, prefix string, seen map[*jsonschema.Schema]bool, out *[]string) {
	if s == nil || seen[s] {
		return
	}
	seen[s] = true
	defer delete(seen, s)

	if len(s.Properties) == 0 {
		return
	}
	keys := make([]string, 0, len(s.Properties))
	for k := range s.Properties {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		prop := s.Properties[k]
		if prop == nil {
			continue
		}
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if prop.Format == ArtifactIDFormat && schemaAcceptsType(prop, "string") {
			*out = append(*out, path)
			continue
		}
		if schemaAcceptsType(prop, "array") && prop.Items != nil {
			if prop.Items.Format == ArtifactIDFormat && schemaAcceptsType(prop.Items, "string") {
				*out = append(*out, path+"[]")
				continue
			}
			if len(prop.Items.Properties) > 0 {
				extractSchemaPaths(prop.Items, path+"[]", seen, out)
			}
		}
		if len(prop.Properties) > 0 {
			extractSchemaPaths(prop, path, seen, out)
		}
	}
}

func schemaAcceptsType(s *jsonschema.Schema, want string) bool {
	if s == nil {
		return true
	}
	if s.Type == "" && len(s.Types) == 0 {
		return true
	}
	if s.Type == want {
		return true
	}
	return slices.Contains(s.Types, want)
}

// isDerivedExcluded reports whether name is hard-excluded from claiming
// ProvenanceDerived (ADR 0012 §5.1).
func isDerivedExcluded(name string) bool {
	if name == "llm" || strings.HasPrefix(name, "llm.") {
		return true
	}
	if name == "runs" || strings.HasPrefix(name, "runs.") {
		return true
	}
	switch name {
	case "agent.run", "human.ask", "artifacts.put", "artifacts.lineage", "env.exec":
		return true
	}
	return false
}

func normalizeProvenance(c *Capability) error {
	c.Provenance = strings.TrimSpace(c.Provenance)
	switch c.Provenance {
	case "", ProvenanceDerived:
	default:
		return Errorf(Invalid, "%s: unknown provenance %q (want %q or empty)", c.Name, c.Provenance, ProvenanceDerived)
	}
	if c.Provenance == ProvenanceDerived && isDerivedExcluded(c.Name) {
		return Errorf(Invalid, "%s: capability may not declare provenance=%q", c.Name, ProvenanceDerived)
	}

	inPaths := make([]string, 0, len(c.ArtifactInputs))
	for _, p := range c.ArtifactInputs {
		inPaths = append(inPaths, strings.TrimSpace(p))
	}
	inPaths = append(inPaths, ExtractArtifactPaths(c.Input)...)
	inPaths = dedupeStrings(inPaths)

	outPaths := make([]string, 0, len(c.ArtifactOutputs))
	for _, p := range c.ArtifactOutputs {
		outPaths = append(outPaths, strings.TrimSpace(p))
	}
	outPaths = append(outPaths, ExtractArtifactPaths(c.Output)...)
	outPaths = dedupeStrings(outPaths)

	for _, p := range inPaths {
		if err := validateArtifactPath(c.Input, p, false); err != nil {
			return Errorf(Invalid, "%s: artifact_inputs %q: %v", c.Name, p, err)
		}
	}
	for _, p := range outPaths {
		if err := validateArtifactPath(c.Output, p, true); err != nil {
			return Errorf(Invalid, "%s: artifact_outputs %q: %v", c.Name, p, err)
		}
	}
	c.ArtifactInputs = inPaths
	c.ArtifactOutputs = outPaths
	return nil
}

func parseArtifactPath(path string) ([]struct {
	name  string
	array bool
}, error) {
	if path == "" {
		return nil, Errorf(Invalid, "empty artifact field path")
	}
	parts := strings.Split(path, ".")
	segs := make([]struct {
		name  string
		array bool
	}, 0, len(parts))
	for _, raw := range parts {
		if raw == "" {
			return nil, Errorf(Invalid, "empty segment in path %q", path)
		}
		isArr := strings.HasSuffix(raw, "[]")
		name := strings.TrimSuffix(raw, "[]")
		if name == "" || strings.ContainsAny(name, "[]") {
			return nil, Errorf(Invalid, "invalid segment %q in path %q", raw, path)
		}
		for _, r := range name {
			if unicode.IsSpace(r) {
				return nil, Errorf(Invalid, "whitespace in path %q", path)
			}
		}
		segs = append(segs, struct {
			name  string
			array bool
		}{name: name, array: isArr})
	}
	return segs, nil
}

func validateArtifactPath(root *jsonschema.Schema, path string, allowNilRoot bool) error {
	segs, err := parseArtifactPath(path)
	if err != nil {
		return err
	}
	if root == nil {
		if allowNilRoot {
			return nil
		}
		return Errorf(Invalid, "requires a schema")
	}
	cur := root
	for i, seg := range segs {
		if cur == nil {
			return nil
		}
		if cur.Type == "" && len(cur.Types) == 0 && len(cur.Properties) == 0 {
			return nil
		}
		if cur.Type == "object" && cur.Properties == nil {
			return nil
		}
		if !schemaAcceptsType(cur, "object") {
			return Errorf(Invalid, "segment %q traverses non-object schema (%s)", seg.name, cur.Type)
		}
		prop, ok := cur.Properties[seg.name]
		if !ok {
			return Errorf(Invalid, "field %q does not exist in schema", seg.name)
		}
		if seg.array {
			if prop != nil && !schemaAcceptsType(prop, "array") {
				return Errorf(Invalid, "field %q is not an array", seg.name)
			}
			if prop == nil {
				cur = nil
			} else {
				cur = prop.Items
			}
		} else {
			cur = prop
		}
		if i == len(segs)-1 && cur != nil && !schemaAcceptsType(cur, "string") {
			return Errorf(Invalid, "leaf field %q is not a string (%s)", seg.name, cur.Type)
		}
	}
	return nil
}

// extractStructArtifactPaths inspects Go struct tags `artifact:"in"` / `artifact:"out"`
// on t and returns their JSON field paths (e.g. "apk", "inputs[]", "nested.id").
func extractStructArtifactPaths(t reflect.Type, wantTag string) []string {
	if t == nil {
		return nil
	}
	var out []string
	walkStructArtifactPaths(t, "", wantTag, map[reflect.Type]bool{}, &out)
	return dedupeStrings(out)
}

func walkStructArtifactPaths(t reflect.Type, prefix, wantTag string, seen map[reflect.Type]bool, out *[]string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	defer delete(seen, t)

	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		jsonTag := f.Tag.Get("json")
		if jsonTag == "-" {
			continue
		}
		name, _, _ := strings.Cut(jsonTag, ",")
		if f.Anonymous && name == "" {
			walkStructArtifactPaths(f.Type, prefix, wantTag, seen, out)
			continue
		}
		if name == "" {
			name = f.Name
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}

		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}

		if hasArtifactTag(f.Tag.Get("artifact"), wantTag) {
			switch {
			case ft.Kind() == reflect.String:
				*out = append(*out, path)
				continue
			case ft.Kind() == reflect.Slice:
				elem := ft.Elem()
				for elem.Kind() == reflect.Pointer {
					elem = elem.Elem()
				}
				if elem.Kind() == reflect.String {
					*out = append(*out, path+"[]")
					continue
				}
			}
		}

		if ft == rawMessageType || ft == bytesType {
			continue
		}
		switch ft.Kind() {
		case reflect.Struct:
			if ft.PkgPath() == "time" && ft.Name() == "Time" {
				continue
			}
			walkStructArtifactPaths(ft, path, wantTag, seen, out)
		case reflect.Slice:
			elem := ft.Elem()
			for elem.Kind() == reflect.Pointer {
				elem = elem.Elem()
			}
			if elem.Kind() == reflect.Struct && !(elem.PkgPath() == "time" && elem.Name() == "Time") {
				walkStructArtifactPaths(elem, path+"[]", wantTag, seen, out)
			}
		}
	}
}

func hasArtifactTag(tag, want string) bool {
	if tag == "" {
		return false
	}
	for _, tok := range strings.Split(tag, ",") {
		if strings.TrimSpace(tok) == want {
			return true
		}
	}
	return false
}

func markSchemaArtifactFormat(root *jsonschema.Schema, paths []string) {
	if root == nil {
		return
	}
	for _, p := range paths {
		segs, err := parseArtifactPath(p)
		if err != nil {
			continue
		}
		cur := root
		for _, seg := range segs {
			if cur == nil || cur.Properties == nil {
				cur = nil
				break
			}
			prop := cur.Properties[seg.name]
			if prop == nil {
				cur = nil
				break
			}
			if seg.array {
				cur = prop.Items
			} else {
				cur = prop
			}
		}
		if cur != nil && cur.Format == "" && schemaAcceptsType(cur, "string") {
			cur.Format = ArtifactIDFormat
		}
	}
}
