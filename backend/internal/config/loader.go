package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Error is a configuration problem, worded for the person who wrote the file.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func errorf(format string, args ...any) error {
	return &Error{fmt.Sprintf(format, args...)}
}

func formatErrors(where string, errs fieldErrors) error {
	lines := []string{where + ": invalid configuration"}
	for _, e := range errs {
		loc := e.loc
		if loc == "" {
			loc = "(root)"
		}
		lines = append(lines, fmt.Sprintf("  - %s: %s", loc, e.msg))
	}
	return &Error{strings.Join(lines, "\n")}
}

// ParseExperiment validates an experiment from decoded YAML or JSON (or any
// Go value of maps, slices, strings and numbers). `where` names the source
// in error messages.
func ParseExperiment(data any, where string) (*ExperimentSpec, error) {
	var spec ExperimentSpec
	if err := decodeStrict(data, where, &spec); err != nil {
		return nil, err
	}
	var errs fieldErrors
	spec.normalize(&errs)
	spec.validate(&errs)
	if len(errs) > 0 {
		return nil, formatErrors(where, errs)
	}
	return &spec, nil
}

// ParseTask validates one task the same way.
func ParseTask(data any, where string) (TaskSpec, error) {
	var task TaskSpec
	if err := decodeStrict(data, where, &task); err != nil {
		return TaskSpec{}, err
	}
	var errs fieldErrors
	task.normalize()
	task.validate("", &errs)
	if len(errs) > 0 {
		return TaskSpec{}, formatErrors(where, errs)
	}
	return task, nil
}

// decodeStrict decodes data into target, reporting unknown keys, bad
// durations and type mismatches with their locations.
func decodeStrict(data any, where string, target any) error {
	value, err := plainJSON(data)
	if err != nil {
		return errorf("%s: %v", where, err)
	}
	if _, ok := value.(map[string]any); !ok {
		return formatErrors(where, fieldErrors{{"(root)", "expected a mapping"}})
	}
	var errs fieldErrors
	checkShape(value, reflect.TypeOf(target).Elem(), "", &errs)
	if len(errs) > 0 {
		return formatErrors(where, errs)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return errorf("%s: %v", where, err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return formatErrors(where, fieldErrors{decodeError(err)})
	}
	return nil
}

// plainJSON turns decoded YAML (or any Go value) into the values
// encoding/json produces: map[string]any, []any, float64, string, bool, nil.
func plainJSON(data any) (any, error) {
	raw, err := json.Marshal(stringKeys(data))
	if err != nil {
		return nil, err
	}
	var value any
	err = json.Unmarshal(raw, &value)
	return value, err
}

// stringKeys converts YAML's map[any]any (non-string keys) to map[string]any.
func stringKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = stringKeys(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[fmt.Sprint(k)] = stringKeys(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = stringKeys(item)
		}
		return out
	}
	return v
}

func readYAML(path string) (any, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, errorf("%s: %v", path, pathErrorReason(err))
	}
	var data any
	if err := yaml.Unmarshal(content, &data); err != nil {
		return nil, errorf("%s: not valid YAML: %v", path, err)
	}
	if data == nil {
		return nil, errorf("%s: file is empty", path)
	}
	return data, nil
}

func pathErrorReason(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// LoadExperiment reads and validates an experiment file.
func LoadExperiment(path string) (*ExperimentSpec, error) {
	data, err := readYAML(path)
	if err != nil {
		return nil, err
	}
	return ParseExperiment(data, path)
}

// LoadTasks returns the experiment's tasks, filtered by Include and cut to
// Limit.
//
// Relative task paths resolve against baseDir, the experiment file's
// directory, so an experiment folder can be moved as a unit. Tasks are
// sorted by id so the same file always yields the same task list.
func LoadTasks(spec *ExperimentSpec, baseDir string) ([]TaskSpec, error) {
	source := spec.Tasks
	var tasks []TaskSpec
	var err error
	switch source.Source {
	case "inline":
		tasks = append([]TaskSpec(nil), source.Items...)
	default:
		p := source.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		if source.Source == "dir" {
			tasks, err = loadDir(p)
		} else {
			tasks, err = loadJSONL(p)
		}
		if err != nil {
			return nil, err
		}
	}

	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	if dupes := duplicates(ids); len(dupes) > 0 {
		return nil, errorf("duplicate task ids: %s", strings.Join(dupes, ", "))
	}
	if len(source.Include) > 0 {
		var kept []TaskSpec
		for _, t := range tasks {
			for _, glob := range source.Include {
				if fnmatch(glob, t.ID) {
					kept = append(kept, t)
					break
				}
			}
		}
		tasks = kept
	}
	if source.Limit != nil && len(tasks) > *source.Limit {
		tasks = tasks[:*source.Limit]
	}
	if len(tasks) == 0 {
		return nil, errorf("the task source matched no tasks")
	}
	return tasks, nil
}

// fnmatch is shell-style, case-sensitive matching: *, ?, [seq] and [!seq].
// Task ids can't contain "/", so path.Match's treatment of it doesn't matter.
func fnmatch(pattern, name string) bool {
	ok, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), name)
	return err == nil && ok
}

func loadDir(dir string) ([]TaskSpec, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, errorf("%s: task directory not found", dir)
	}
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		return nil, errorf("%s: %v", dir, pathErrorReason(err))
	}
	var tasks []TaskSpec
	for _, entry := range entries {
		taskFile := filepath.Join(dir, entry.Name(), "task.yaml")
		if info, err := os.Stat(taskFile); err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := readYAML(taskFile)
		if err != nil {
			return nil, err
		}
		obj, ok := data.(map[string]any)
		if !ok {
			return nil, errorf("%s: expected a mapping", taskFile)
		}
		if _, ok := obj["id"]; !ok {
			obj["id"] = entry.Name()
		}
		promptFile := filepath.Join(dir, entry.Name(), "prompt.md")
		if _, ok := obj["prompt"]; !ok {
			if prompt, err := os.ReadFile(promptFile); err == nil {
				obj["prompt"] = string(prompt)
			}
		}
		task, err := ParseTask(obj, taskFile)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func loadJSONL(file string) ([]TaskSpec, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, errorf("%s: %v", file, pathErrorReason(err))
	}
	defer f.Close()

	var tasks []TaskSpec
	reader := bufio.NewReader(f)
	for lineno := 1; ; lineno++ {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			return nil, errorf("%s: %v", file, readErr)
		}
		if strings.TrimSpace(line) != "" {
			where := fmt.Sprintf("%s:%d", file, lineno)
			var data any
			if err := json.Unmarshal([]byte(line), &data); err != nil {
				return nil, errorf("%s: not valid JSON: %v", where, err)
			}
			task, err := ParseTask(data, where)
			if err != nil {
				return nil, err
			}
			tasks = append(tasks, task)
		}
		if readErr == io.EOF {
			return tasks, nil
		}
	}
}
