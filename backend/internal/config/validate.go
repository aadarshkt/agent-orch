package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// fieldError is one problem, at a dotted location like "agents.0.models".
type fieldError struct {
	loc string
	msg string
}

type fieldErrors []fieldError

func (e *fieldErrors) add(loc, format string, args ...any) {
	*e = append(*e, fieldError{loc, fmt.Sprintf(format, args...)})
}

func join(loc, part string) string {
	if loc == "" {
		return part
	}
	return loc + "." + part
}

// checkShape walks decoded JSON against a Go type before it is decoded into
// it, so every problem is reported with its location:
//
//   - unknown keys are errors: a misspelled `budjet:` must not silently vanish;
//   - durations (Seconds) must parse.
func checkShape(value any, t reflect.Type, loc string, errs *fieldErrors) {
	if t == reflect.TypeFor[Seconds]() {
		if value != nil {
			if _, err := ParseDuration(value); err != nil {
				errs.add(loc, "%v", err)
			}
		}
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := value.(map[string]any)
		if !ok {
			return // decoding reports the type error
		}
		fields := jsonFields(t)
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			f, ok := fields[k]
			if !ok {
				errs.add(join(loc, k), "unknown field")
				continue
			}
			checkShape(obj[k], f, join(loc, k), errs)
		}
	case reflect.Slice:
		items, ok := value.([]any)
		if !ok {
			return
		}
		for i, item := range items {
			checkShape(item, t.Elem(), join(loc, strconv.Itoa(i)), errs)
		}
	case reflect.Map:
		obj, ok := value.(map[string]any)
		if !ok {
			return
		}
		for k, item := range obj {
			checkShape(item, t.Elem(), join(loc, k), errs)
		}
	}
}

// jsonFields maps each JSON key of a struct type to its field's type.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = f.Type
	}
	return fields
}

// decodeError turns an encoding/json error into a located field error.
func decodeError(err error) fieldError {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		loc := typeErr.Field
		if loc == "" {
			loc = "(root)"
		}
		return fieldError{loc, fmt.Sprintf("expected %s, got %s", typeName(typeErr.Type), typeErr.Value)}
	}
	return fieldError{"(root)", strings.TrimPrefix(err.Error(), "json: ")}
}

func typeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Int, reflect.Int64:
		return "an integer"
	case reflect.Float64:
		return "a number"
	case reflect.Bool:
		return "a boolean"
	case reflect.Slice:
		return "a list"
	case reflect.Map, reflect.Struct:
		return "a mapping"
	}
	return t.String()
}

// ── normalization and rules ──────────────────────────────────────────────

func (a *AgentSpec) normalize(loc string, errs *fieldErrors) {
	if len(a.Model) > 0 {
		var one string
		var many []string
		switch {
		case json.Unmarshal(a.Model, &one) == nil:
			many = []string{one}
		case json.Unmarshal(a.Model, &many) == nil:
		default:
			errs.add(join(loc, "model"), "expected a string or a list of strings")
		}
		if a.Models == nil {
			a.Models = many
		}
		a.Model = nil
	}
	if a.Env == nil {
		a.Env = map[string]string{}
	}
	if a.Params == nil {
		a.Params = map[string]any{}
	}
}

func (t *TaskSpec) normalize() {
	if t.Setup == nil {
		t.Setup = []string{}
	}
	if t.Check == nil {
		t.Check = []string{}
	}
	if t.Metadata == nil {
		t.Metadata = map[string]any{}
	}
}

func (t *TaskSpec) validate(loc string, errs *fieldErrors) {
	if !taskIDRE.MatchString(t.ID) {
		errs.add(join(loc, "id"), "task id must be 1-128 chars of [A-Za-z0-9_.-], starting with a letter or digit")
	}
	if t.Prompt == "" {
		errs.add(join(loc, "prompt"), "field required")
	}
	if t.Repo != nil {
		t.Repo.validate(join(loc, "repo"), errs)
	}
	total := 0
	for name, content := range t.Files {
		if !validRelPath(name) {
			errs.add(join(join(loc, "files"), name), "must be a relative path without '..' segments")
		}
		total += len(content)
	}
	if total > MaxTaskFilesBytes {
		errs.add(join(loc, "files"), "files total %d bytes; the limit is %d", total, MaxTaskFilesBytes)
	}
}

// validRelPath is a slash-separated relative path that stays where it is put.
func validRelPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (s *Source) validate(loc string, errs *fieldErrors) {
	if s.Repo == "" {
		errs.add(join(loc, "repo"), "field required")
	}
	if s.Ref == "" {
		errs.add(join(loc, "ref"), "field required")
	}
}

func (r *RuntimeSpec) normalize() {
	if r.Command == nil {
		r.Command = []string{}
	}
	if r.Env == nil {
		r.Env = map[string]string{}
	}
	if r.Secrets == nil {
		r.Secrets = []string{}
	}
}

func (e *ExperimentSpec) normalize(errs *fieldErrors) {
	for i := range e.Agents {
		e.Agents[i].normalize(join("agents", strconv.Itoa(i)), errs)
	}
	for i := range e.Runtimes {
		e.Runtimes[i].normalize()
	}
	for i := range e.Tasks.Items {
		e.Tasks.Items[i].normalize()
	}
	for i := range e.Graders {
		if e.Graders[i].Command == nil {
			e.Graders[i].Command = []string{}
		}
	}
	if e.Agents == nil {
		e.Agents = []AgentSpec{}
	}
	if e.Runtimes == nil {
		e.Runtimes = []RuntimeSpec{}
	}
	if e.Graders == nil {
		e.Graders = []GraderSpec{}
	}
	if e.Tasks.Items == nil {
		e.Tasks.Items = []TaskSpec{}
	}
	if e.Tasks.Include == nil {
		e.Tasks.Include = []string{}
	}
	if e.Limits.PerModel == nil {
		e.Limits.PerModel = map[string]int{}
	}
	if e.Sandbox.EgressAllow == nil {
		e.Sandbox.EgressAllow = []string{}
	}
}

func (e *ExperimentSpec) validate(errs *fieldErrors) {
	if e.Version != 1 {
		errs.add("version", "only version 1 is supported")
	}
	if e.Name == "" {
		errs.add("name", "field required")
	}

	src := e.Tasks
	switch src.Source {
	case "":
		errs.add("tasks", "field required")
	case "dir", "jsonl", "inline":
		if src.Source == "inline" && len(src.Items) == 0 {
			errs.add("tasks", "inline task source needs `items`")
		}
		if src.Source != "inline" && src.Path == "" {
			errs.add("tasks", "%s task source needs `path`", src.Source)
		}
	default:
		errs.add("tasks.source", "must be one of dir, jsonl, inline")
	}
	if src.Limit != nil && *src.Limit < 1 {
		errs.add("tasks.limit", "must be at least 1")
	}
	for i := range src.Items {
		src.Items[i].validate(join("tasks.items", strconv.Itoa(i)), errs)
	}

	if len(e.Agents) == 0 {
		errs.add("agents", "at least one agent is required")
	}
	for i, a := range e.Agents {
		loc := join("agents", strconv.Itoa(i))
		if a.Name == "" {
			errs.add(join(loc, "name"), "field required")
		}
		if a.Runtime == "" {
			errs.add(join(loc, "runtime"), "field required")
		}
		if len(a.Models) == 0 {
			errs.add(join(loc, "models"), "at least one model is required")
		}
	}
	for i, r := range e.Runtimes {
		loc := join("runtimes", strconv.Itoa(i))
		if r.Name == "" {
			errs.add(join(loc, "name"), "field required")
		}
		if r.Image == "" {
			errs.add(join(loc, "image"), "field required")
		}
	}

	if e.Seeds < 1 || e.Seeds > 100 {
		errs.add("seeds", "must be between 1 and 100")
	}
	if e.Budget.PerTrialUSD != nil && *e.Budget.PerTrialUSD <= 0 {
		errs.add("budget.per_trial_usd", "must be greater than 0")
	}
	if e.Budget.TotalUSD != nil && *e.Budget.TotalUSD <= 0 {
		errs.add("budget.total_usd", "must be greater than 0")
	}
	if e.Limits.MaxConcurrency != nil && *e.Limits.MaxConcurrency < 1 {
		errs.add("limits.max_concurrency", "must be at least 1")
	}
	if e.Limits.MaxAttempts < 1 {
		errs.add("limits.max_attempts", "must be at least 1")
	}
	switch e.Sandbox.Network {
	case "gateway-only", "allowlist", "none":
	default:
		errs.add("sandbox.network", "must be one of gateway-only, allowlist, none")
	}
	for i, g := range e.Graders {
		loc := join("graders", strconv.Itoa(i))
		if g.Type != "command" {
			errs.add(join(loc, "type"), "must be \"command\"")
		}
		if g.Name == "" {
			errs.add(join(loc, "name"), "field required")
		}
	}

	for _, group := range []struct {
		label string
		names []string
	}{
		{"agent", namesOf(e.Agents, func(a AgentSpec) string { return a.Name })},
		{"runtime", namesOf(e.Runtimes, func(r RuntimeSpec) string { return r.Name })},
		{"grader", namesOf(e.Graders, func(g GraderSpec) string { return g.Name })},
	} {
		if dupes := duplicates(group.names); len(dupes) > 0 {
			errs.add("(root)", "duplicate %s names: %s", group.label, strings.Join(dupes, ", "))
		}
	}
}

func namesOf[T any](items []T, name func(T) string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = name(item)
	}
	return out
}

// duplicates returns the values that occur more than once, sorted.
func duplicates(values []string) []string {
	seen := map[string]int{}
	for _, v := range values {
		seen[v]++
	}
	var dupes []string
	for v, n := range seen {
		if n > 1 {
			dupes = append(dupes, v)
		}
	}
	sort.Strings(dupes)
	return dupes
}
