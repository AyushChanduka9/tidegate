// Package guard checks a version before any server sees it.
package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"tidegate/internal/keydef"
)

// Check returns every problem found, so an author can fix them in one go.
// stable is nil when the key has no stable version yet.
func Check(def *keydef.Definition, content, stable []byte) error {
	var errs []error
	g := def.Guards
	if g.MaxBytes > 0 && int64(len(content)) > g.MaxBytes {
		errs = append(errs, fmt.Errorf("size: %d bytes, limit %d", len(content), g.MaxBytes))
	}
	if g.MaxGrowthRatio > 0 && len(stable) > 0 {
		if ratio := float64(len(content)) / float64(len(stable)); ratio > g.MaxGrowthRatio {
			errs = append(errs, fmt.Errorf("growth: %.2fx the stable version, limit %.2fx", ratio, g.MaxGrowthRatio))
		}
	}
	if def.Format == "text" {
		return errors.Join(errs...)
	}
	doc, err := decode(def.Format, content)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("format: %w", err))...)
	}
	if g.SchemaInline != "" {
		if err := checkSchema(g.SchemaInline, doc); err != nil {
			errs = append(errs, fmt.Errorf("schema: %w", err))
		}
	}
	if g.MaxItems != nil {
		if n, err := countItems(doc, g.MaxItems.Path); err != nil {
			errs = append(errs, fmt.Errorf("max_items: %w", err))
		} else if n > g.MaxItems.Limit {
			errs = append(errs, fmt.Errorf("max_items: %d items at %s, limit %d", n, g.MaxItems.Path, g.MaxItems.Limit))
		}
	}
	return errors.Join(errs...)
}

// ValidateSchema reports whether a schema compiles, so a broken one is refused
// when the key is applied and not at the first publish.
func ValidateSchema(schema string) error {
	_, err := compile(schema)
	return err
}

func decode(format string, content []byte) (any, error) {
	if format == "yaml" {
		j, err := yaml.YAMLToJSON(content)
		if err != nil {
			return nil, err
		}
		content = j
	}
	// The schema library's decoder keeps numbers exact and refuses trailing data.
	return jsonschema.UnmarshalJSON(strings.NewReader(string(content)))
}

func compile(schema string) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(schema))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(noLoader{})
	if err := c.AddResource("inline.json", doc); err != nil {
		return nil, err
	}
	return c.Compile("inline.json")
}

// noLoader stops a schema's $ref from making the control plane fetch URLs or
// read local files.
type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external $ref %s is not allowed", url)
}

func checkSchema(schema string, doc any) error {
	s, err := compile(schema)
	if err != nil {
		return err
	}
	return s.Validate(doc)
}

// countItems supports plain paths such as $.features or $.a.b.
func countItems(doc any, path string) (int, error) {
	rest, ok := strings.CutPrefix(path, "$")
	if !ok {
		return 0, fmt.Errorf("path %q must start with $", path)
	}
	cur := doc
	for _, name := range strings.Split(strings.TrimPrefix(rest, "."), ".") {
		if name == "" {
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return 0, fmt.Errorf("%s: %q has no parent object", path, name)
		}
		if cur, ok = m[name]; !ok {
			return 0, fmt.Errorf("%s: %q is missing", path, name)
		}
	}
	switch v := cur.(type) {
	case []any:
		return len(v), nil
	case map[string]any:
		return len(v), nil
	}
	return 0, fmt.Errorf("%s is not a list or an object", path)
}

// ChangeSize counts the lines that differ between two versions, after JSON is
// indented so a one-line file still produces a useful number.
func ChangeSize(a, b []byte) int {
	left := map[string]int{}
	for _, l := range lines(a) {
		left[l]++
	}
	changed := 0
	for _, l := range lines(b) {
		if left[l] > 0 {
			left[l]--
		} else {
			changed++
		}
	}
	for _, n := range left {
		changed += n
	}
	return changed
}

func lines(content []byte) []string {
	if len(content) == 0 {
		return nil
	}
	var doc any
	if json.Unmarshal(content, &doc) == nil {
		if out, err := json.MarshalIndent(doc, "", " "); err == nil {
			content = out
		}
	}
	return strings.Split(string(content), "\n")
}
