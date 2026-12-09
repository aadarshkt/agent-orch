package hunt

import (
	"encoding/json"

	"gopkg.in/yaml.v3"
)

// yamlToPlain decodes YAML into the map[string]any shape the config loader
// takes.
func yamlToPlain(raw []byte) (map[string]any, error) {
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	js, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	err = json.Unmarshal(js, &m)
	return m, err
}
