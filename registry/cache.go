package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/craggy-io/foundation-kit/canonjson"
	"github.com/google/jsonschema-go/jsonschema"
)

// Cache policy kinds (ADR 0047).
const (
	CacheNever                  = "never"
	CacheDeterministic          = "deterministic"
	CacheTimed                  = "timed"
	CacheImplementationResolved = "resolved"

	maxTimedCacheSeconds int64 = 365 * 24 * 60 * 60
)

// CacheRecheck schedules independent recomputation every Nth deterministic hit
// to detect drifted or misdeclared policies.
type CacheRecheck struct {
	Every int `json:"every" yaml:"every"`
}

// CachePolicy declares a capability's result-caching intent (ADR 0047).
// Registration validates the policy against the capability's schema and
// metadata; the host kernel and cache service decide whether reuse is honoured
// at runtime.
type CachePolicy struct {
	Kind            string        `json:"kind" yaml:"kind"`
	Inputs          []string      `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Params          []string      `json:"params,omitempty" yaml:"params,omitempty"`
	Implementation  string        `json:"implementation,omitempty" yaml:"implementation,omitempty"`
	EnvProfiles     []string      `json:"envProfiles,omitempty" yaml:"env_profiles,omitempty"`
	EnvProfileParam string        `json:"envProfileParam,omitempty" yaml:"env_profile_param,omitempty"`
	ForceParam      string        `json:"forceParam,omitempty" yaml:"force_param,omitempty"`
	TimeoutParam    string        `json:"timeoutParam,omitempty" yaml:"timeout_param,omitempty"`
	Seconds         int64         `json:"seconds,omitempty" yaml:"seconds,omitempty"`
	Recheck         *CacheRecheck `json:"recheck,omitempty" yaml:"recheck,omitempty"`
	// Compare names the output fields that identify a result. Two computations
	// agree when these fields are equal, whatever the rest of the output and the
	// bytes of its artifacts. Without it the whole output and every artifact
	// must be the same. It is for a tool that writes equal content in different
	// bytes, and the fields must then measure that content.
	Compare []string `json:"compare,omitempty" yaml:"compare,omitempty"`
}

func cloneCachePolicy(p *CachePolicy) *CachePolicy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Inputs = append([]string(nil), p.Inputs...)
	cp.Params = append([]string(nil), p.Params...)
	cp.EnvProfiles = append([]string(nil), p.EnvProfiles...)
	cp.Compare = append([]string(nil), p.Compare...)
	if p.Recheck != nil {
		rc := *p.Recheck
		cp.Recheck = &rc
	}
	return &cp
}

// CallOutcome reports execution-level cache metadata for one direct capability
// invocation without altering the capability's returned JSON payload.
type CallOutcome struct {
	CacheReused bool   `json:"reused"`
	CacheKey    string `json:"cacheKey,omitempty"`
	CacheReason string `json:"reason,omitempty"`
}

// CallOutcomeHandle captures the CallOutcome recorded by the direct child job
// started with the context returned by WithCallOutcome.
type CallOutcomeHandle struct {
	mu  sync.Mutex
	out CallOutcome
}

// Load returns the recorded CallOutcome.
func (h *CallOutcomeHandle) Load() CallOutcome {
	if h == nil {
		return CallOutcome{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.out
}

func (h *CallOutcomeHandle) store(o CallOutcome) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.out = o
	h.mu.Unlock()
}

type (
	pendingCallOutcomeKeyType struct{}
	activeCallOutcomeKeyType  struct{}
)

var (
	pendingCallOutcomeKey = pendingCallOutcomeKeyType{}
	activeCallOutcomeKey  = activeCallOutcomeKeyType{}
)

// WithCallOutcome attaches a pending CallOutcomeHandle consumed exclusively by
// the next View.Start / View.Invoke call on the returned context. Nested child
// calls made inside that capability's handler do not overwrite the handle.
func WithCallOutcome(ctx context.Context) (context.Context, *CallOutcomeHandle) {
	if ctx == nil {
		ctx = context.Background()
	}
	h := &CallOutcomeHandle{}
	return context.WithValue(ctx, pendingCallOutcomeKey, h), h
}

// ForwardCallOutcome re-stages the current job's active CallOutcomeHandle as
// pending so a middleware that redirects the entire call (such as strategy
// binding redirection) forwards the target job's cache outcome to the caller.
func ForwardCallOutcome(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	h, _ := ctx.Value(activeCallOutcomeKey).(*CallOutcomeHandle)
	if h == nil {
		return ctx
	}
	return context.WithValue(ctx, pendingCallOutcomeKey, h)
}

// RecordCallOutcome records outcome on the current job's active handle, if the
// direct caller requested one via WithCallOutcome.
func RecordCallOutcome(ctx context.Context, outcome CallOutcome) {
	if ctx == nil {
		return
	}
	if h, _ := ctx.Value(activeCallOutcomeKey).(*CallOutcomeHandle); h != nil {
		h.store(outcome)
	}
}

func activateCallOutcome(parentCtx, jobCtx context.Context) context.Context {
	var pending *CallOutcomeHandle
	if parentCtx != nil {
		pending, _ = parentCtx.Value(pendingCallOutcomeKey).(*CallOutcomeHandle)
	}
	jobCtx = context.WithValue(jobCtx, pendingCallOutcomeKey, (*CallOutcomeHandle)(nil))
	return context.WithValue(jobCtx, activeCallOutcomeKey, pending)
}

func isCacheExcluded(name, kind string) bool {
	for _, prefix := range []string{
		"gates", "eval", "runs", "memory", "workbench",
		"env", "signals", "rules", "host",
	} {
		if name == prefix || strings.HasPrefix(name, prefix+".") {
			return true
		}
	}
	switch name {
	case "agent.run", "human.ask",
		"artifacts.put", "artifacts.assert",
		"records.put", "records.delete":
		return true
	}
	if kind == CacheDeterministic && (name == "llm" || strings.HasPrefix(name, "llm.")) {
		return true
	}
	return false
}

func isEmptySchema(s *jsonschema.Schema) bool {
	if s == nil {
		return false
	}
	return s.Type == "" && len(s.Types) == 0 && len(s.Properties) == 0 &&
		s.Items == nil && s.AdditionalProperties == nil && len(s.AllOf) == 0 &&
		len(s.AnyOf) == 0 && len(s.OneOf) == 0 && s.Not == nil &&
		len(s.Enum) == 0 && s.Const == nil && s.Ref == ""
}

func schemaIsClosedObject(s *jsonschema.Schema) bool {
	if s == nil {
		return false
	}
	isObj := s.Type == "object" || (s.Type == "" && len(s.Types) == 1 && s.Types[0] == "object")
	if !isObj {
		return false
	}
	if len(s.PatternProperties) > 0 {
		return false
	}
	if s.AdditionalProperties == nil || s.AdditionalProperties.Not == nil {
		return false
	}
	return isEmptySchema(s.AdditionalProperties.Not)
}

func schemaIsExactScalar(s *jsonschema.Schema, allowed ...string) bool {
	if s == nil {
		return false
	}
	if s.Type != "" {
		return slices.Contains(allowed, s.Type)
	}
	if len(s.Types) == 1 {
		return slices.Contains(allowed, s.Types[0])
	}
	return false
}

func normalizeCachePolicy(c *Capability) error {
	if c.Cache == nil {
		return nil
	}
	p := cloneCachePolicy(c.Cache)
	p.Kind = strings.TrimSpace(p.Kind)
	switch p.Kind {
	case CacheNever:
		if len(p.Inputs) > 0 || len(p.Params) > 0 || strings.TrimSpace(p.Implementation) != "" ||
			len(p.EnvProfiles) > 0 || strings.TrimSpace(p.EnvProfileParam) != "" ||
			strings.TrimSpace(p.ForceParam) != "" || strings.TrimSpace(p.TimeoutParam) != "" ||
			p.Seconds != 0 || p.Recheck != nil || len(p.Compare) > 0 {
			return Errorf(Invalid, "%s: cache policy kind=%q accepts no other policy fields", c.Name, CacheNever)
		}
		c.Cache = p
		return nil
	case CacheDeterministic, CacheTimed:
	default:
		return Errorf(Invalid, "%s: unknown cache policy kind %q (want %q, %q, or %q)",
			c.Name, p.Kind, CacheNever, CacheDeterministic, CacheTimed)
	}

	if isCacheExcluded(c.Name, p.Kind) || c.HasTag("gate-verifier") {
		return Errorf(Invalid, "%s: capability is ineligible for cache policy kind=%q", c.Name, p.Kind)
	}
	if c.Effects.Has(Destructive) {
		return Errorf(Invalid, "%s: destructive capability may not declare cache policy kind=%q", c.Name, p.Kind)
	}
	if !schemaIsClosedObject(c.Input) {
		return Errorf(Invalid, "%s: cache policy kind=%q requires a closed object input schema (additionalProperties: false)", c.Name, p.Kind)
	}
	if c.Output == nil {
		return Errorf(Invalid, "%s: cache policy kind=%q requires a non-nil output schema", c.Name, p.Kind)
	}

	p.Implementation = strings.TrimSpace(p.Implementation)
	if p.Implementation == "" {
		p.Implementation = CacheImplementationResolved
	}
	if p.Implementation != CacheImplementationResolved {
		return Errorf(Invalid, "%s: unsupported cache implementation mode %q (want %q)",
			c.Name, p.Implementation, CacheImplementationResolved)
	}

	switch p.Kind {
	case CacheDeterministic:
		if p.Seconds != 0 {
			return Errorf(Invalid, "%s: deterministic cache policy must not set seconds", c.Name)
		}
		if p.Recheck != nil && p.Recheck.Every < 1 {
			return Errorf(Invalid, "%s: cache recheck.every must be >= 1, got %d", c.Name, p.Recheck.Every)
		}
	case CacheTimed:
		if p.Seconds < 1 || p.Seconds > maxTimedCacheSeconds {
			return Errorf(Invalid, "%s: timed cache policy requires seconds in 1..%d, got %d",
				c.Name, maxTimedCacheSeconds, p.Seconds)
		}
		if p.Recheck != nil {
			return Errorf(Invalid, "%s: cache recheck is only supported on deterministic policies", c.Name)
		}
		if len(p.Compare) > 0 {
			return Errorf(Invalid, "%s: cache compare is only supported on deterministic policies", c.Name)
		}
	}

	for i, raw := range p.Compare {
		f := strings.TrimSpace(raw)
		if _, ok := c.Output.Properties[f]; !ok {
			return Errorf(Invalid, "%s: cache.compare field %q is not in output schema", c.Name, raw)
		}
		if slices.Contains(p.Compare[:i], f) {
			return Errorf(Invalid, "%s: cache.compare field %q appears twice", c.Name, f)
		}
		// An optional field that is absent twice would agree without evidence.
		if !slices.Contains(c.Output.Required, f) {
			return Errorf(Invalid, "%s: cache.compare field %q must be a required output", c.Name, f)
		}
		p.Compare[i] = f
	}

	// Map declared artifact input fields by top-level property name. Nested
	// artifact handle paths inside object parameters are rejected on cached
	// capabilities so every artifact handle is explicitly resolved via inputs.
	artifactTopFields := make(map[string]bool, len(c.ArtifactInputs))
	for _, ap := range c.ArtifactInputs {
		if strings.Contains(ap, ".") {
			return Errorf(Invalid, "%s: cached capability may not hide nested artifact input %q inside an object parameter", c.Name, ap)
		}
		top := strings.TrimSuffix(ap, "[]")
		artifactTopFields[top] = true
	}

	props := c.Input.Properties
	roles := make(map[string]string, len(props))

	normInputs := make([]string, 0, len(p.Inputs))
	for _, raw := range p.Inputs {
		f := strings.TrimSpace(raw)
		if strings.HasSuffix(f, "[]") {
			base := strings.TrimSuffix(f, "[]")
			if prop, ok := props[base]; ok && prop != nil && schemaAcceptsType(prop, "array") {
				f = base
			}
		}
		if f == "" || strings.ContainsAny(f, ".[]") {
			return Errorf(Invalid, "%s: invalid cache.inputs field %q", c.Name, raw)
		}
		if _, ok := props[f]; !ok {
			return Errorf(Invalid, "%s: cache.inputs field %q is not in input schema", c.Name, f)
		}
		if prev, dup := roles[f]; dup {
			return Errorf(Invalid, "%s: input field %q appears multiple times (%s and inputs)", c.Name, f, prev)
		}
		if !artifactTopFields[f] {
			return Errorf(Invalid, "%s: cache.inputs field %q is not a declared artifact input", c.Name, f)
		}
		roles[f] = "inputs"
		normInputs = append(normInputs, f)
	}
	p.Inputs = normInputs

	normParams := make([]string, 0, len(p.Params))
	for _, raw := range p.Params {
		f := strings.TrimSpace(raw)
		if f == "" || strings.ContainsAny(f, ".[]") {
			return Errorf(Invalid, "%s: invalid cache.params field %q", c.Name, raw)
		}
		if _, ok := props[f]; !ok {
			return Errorf(Invalid, "%s: cache.params field %q is not in input schema", c.Name, f)
		}
		if prev, dup := roles[f]; dup {
			return Errorf(Invalid, "%s: input field %q has overlapping cache roles (%s and params)", c.Name, f, prev)
		}
		if artifactTopFields[f] {
			return Errorf(Invalid, "%s: artifact handle field %q must be declared in cache.inputs, not cache.params", c.Name, f)
		}
		roles[f] = "params"
		normParams = append(normParams, f)
	}
	p.Params = normParams

	p.ForceParam = strings.TrimSpace(p.ForceParam)
	if p.ForceParam != "" {
		prop, ok := props[p.ForceParam]
		if !ok {
			return Errorf(Invalid, "%s: cache.force_param %q is not in input schema", c.Name, p.ForceParam)
		}
		if prev, dup := roles[p.ForceParam]; dup {
			return Errorf(Invalid, "%s: cache.force_param %q overlaps %s", c.Name, p.ForceParam, prev)
		}
		if !schemaIsExactScalar(prop, "boolean") {
			return Errorf(Invalid, "%s: cache.force_param %q must have boolean schema", c.Name, p.ForceParam)
		}
		roles[p.ForceParam] = "force_param"
	}

	p.TimeoutParam = strings.TrimSpace(p.TimeoutParam)
	if p.TimeoutParam != "" {
		prop, ok := props[p.TimeoutParam]
		if !ok {
			return Errorf(Invalid, "%s: cache.timeout_param %q is not in input schema", c.Name, p.TimeoutParam)
		}
		if prev, dup := roles[p.TimeoutParam]; dup {
			return Errorf(Invalid, "%s: cache.timeout_param %q overlaps %s", c.Name, p.TimeoutParam, prev)
		}
		if !schemaIsExactScalar(prop, "integer", "number") {
			return Errorf(Invalid, "%s: cache.timeout_param %q must have integer or number schema", c.Name, p.TimeoutParam)
		}
		roles[p.TimeoutParam] = "timeout_param"
	}

	if len(props) > 0 {
		names := make([]string, 0, len(props))
		for k := range props {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if roles[k] == "" {
				return Errorf(Invalid, "%s: input schema field %q is omitted from cache policy", c.Name, k)
			}
		}
	}

	if len(p.EnvProfiles) > 0 {
		normProfs := make([]string, 0, len(p.EnvProfiles))
		for _, raw := range p.EnvProfiles {
			prof := strings.TrimSpace(raw)
			if prof == "" {
				return Errorf(Invalid, "%s: cache.env_profiles contains an empty profile name", c.Name)
			}
			normProfs = append(normProfs, prof)
		}
		p.EnvProfiles = dedupeStrings(normProfs)
	}
	p.EnvProfileParam = strings.TrimSpace(p.EnvProfileParam)
	if p.EnvProfileParam != "" {
		prop, ok := props[p.EnvProfileParam]
		if !ok {
			return Errorf(Invalid, "%s: cache.env_profile_param %q is not in input schema", c.Name, p.EnvProfileParam)
		}
		if roles[p.EnvProfileParam] != "params" {
			return Errorf(Invalid, "%s: cache.env_profile_param %q must also be listed in cache.params", c.Name, p.EnvProfileParam)
		}
		if !schemaIsExactScalar(prop, "string") {
			return Errorf(Invalid, "%s: cache.env_profile_param %q must have string schema", c.Name, p.EnvProfileParam)
		}
	}

	c.Cache = p
	return nil
}

// ValidateSchemaJSON validates raw JSON bytes against s using the registry's
// process-wide interned schema resolver. A nil schema accepts any valid JSON.
func ValidateSchemaJSON(s *jsonschema.Schema, raw json.RawMessage) error {
	if !json.Valid(raw) {
		return Errorf(Invalid, "payload is not valid JSON")
	}
	if s == nil {
		return nil
	}
	_, res, err := internSchema(s)
	if err != nil {
		return Errorf(Invalid, "schema: %v", err)
	}
	if err := validateAgainst(res, raw); err != nil {
		return Errorf(Invalid, "%v", unwrapMessage(err))
	}
	return nil
}

// ApplySchemaDefaults resolves declared JSON Schema default values for omitted
// object properties in raw while preserving field names, array order, and the
// distinction between an absent property without a default and an explicit null.
// Output is encoded in canonical JSON form.
func ApplySchemaDefaults(s *jsonschema.Schema, raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, Errorf(Invalid, "decode JSON: %v", err)
	}
	resolved, err := applyDefaultsAt(s, val)
	if err != nil {
		return nil, err
	}
	out, err := canonjson.Marshal(resolved)
	if err != nil {
		return nil, Errorf(Invalid, "canonicalize JSON: %v", err)
	}
	return json.RawMessage(out), nil
}

func applyDefaultsAt(s *jsonschema.Schema, val any) (any, error) {
	if s == nil {
		return val, nil
	}
	switch typed := val.(type) {
	case map[string]any:
		if len(s.Properties) == 0 {
			return typed, nil
		}
		out := make(map[string]any, max(len(typed), len(s.Properties)))
		for k, v := range typed {
			if prop := s.Properties[k]; prop != nil && v != nil {
				rv, err := applyDefaultsAt(prop, v)
				if err != nil {
					return nil, err
				}
				out[k] = rv
			} else {
				out[k] = v
			}
		}
		for k, prop := range s.Properties {
			if _, present := out[k]; present || prop == nil || len(prop.Default) == 0 {
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(prop.Default))
			dec.UseNumber()
			var defVal any
			if err := dec.Decode(&defVal); err != nil {
				return nil, Errorf(Invalid, "decode schema default for %q: %v", k, err)
			}
			rv, err := applyDefaultsAt(prop, defVal)
			if err != nil {
				return nil, err
			}
			out[k] = rv
		}
		return out, nil
	case []any:
		if s.Items == nil {
			return typed, nil
		}
		out := make([]any, len(typed))
		for i, elem := range typed {
			rv, err := applyDefaultsAt(s.Items, elem)
			if err != nil {
				return nil, err
			}
			out[i] = rv
		}
		return out, nil
	default:
		return val, nil
	}
}
