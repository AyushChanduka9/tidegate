// Package keydef holds the definition of a config key: who receives it, what
// must be true before it ships, and how its health is judged.
package keydef

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"
)

const (
	SourceHuman   = "human"
	SourceMachine = "machine"
)

type Definition struct {
	Key         string            `yaml:"key" json:"key"`
	Env         string            `yaml:"env" json:"env"`
	Owner       string            `yaml:"owner" json:"owner"`
	Description string            `yaml:"description" json:"description,omitempty"`
	Format      string            `yaml:"format" json:"format"`
	Source      string            `yaml:"source" json:"source"`
	Selector    map[string]string `yaml:"selector" json:"selector"`
	Strata      []string          `yaml:"strata" json:"strata"`
	Consumers   []Consumer        `yaml:"consumers" json:"consumers"`
	Guards      Guards            `yaml:"guards" json:"guards"`
	Plan        Plan              `yaml:"plan" json:"plan"`
	Checks      []Check           `yaml:"checks" json:"checks"`
}

type Consumer struct {
	Service string `yaml:"service" json:"service"`
	Tier    int    `yaml:"tier" json:"tier"`
}

type Guards struct {
	// Schema is a path in the YAML a person writes. The CLI replaces it with
	// the file's contents in SchemaInline, so the control plane never reads
	// files named by a client.
	Schema         string    `yaml:"schema" json:"schema,omitempty"`
	SchemaInline   string    `yaml:"schema_inline" json:"schema_inline,omitempty"`
	MaxBytes       int64     `yaml:"max_bytes" json:"max_bytes,omitempty"`
	MaxGrowthRatio float64   `yaml:"max_growth_ratio" json:"max_growth_ratio,omitempty"`
	MaxItems       *MaxItems `yaml:"max_items" json:"max_items,omitempty"`
}

type MaxItems struct {
	Path  string `yaml:"path" json:"path"`
	Limit int    `yaml:"limit" json:"limit"`
}

type Plan struct {
	Profile string `yaml:"profile" json:"profile"`
}

const (
	CheckRatio    = "ratio"
	CheckQuantile = "quantile"
)

type Check struct {
	Name           string  `yaml:"name" json:"name"`
	Type           string  `yaml:"type" json:"type"`
	Bad            string  `yaml:"bad" json:"bad,omitempty"`
	Total          string  `yaml:"total" json:"total,omitempty"`
	MinRequests    float64 `yaml:"min_requests" json:"min_requests"`
	MaxAbsIncrease float64 `yaml:"max_abs_increase" json:"max_abs_increase,omitempty"`
	Alpha          float64 `yaml:"alpha" json:"alpha,omitempty"`
	Histogram      string  `yaml:"histogram" json:"histogram,omitempty"`
	Quantile       float64 `yaml:"quantile" json:"quantile,omitempty"`
	MaxRatio       float64 `yaml:"max_ratio" json:"max_ratio,omitempty"`
}

// Key names become directory names on every server, so the alphabet is strict.
var (
	keyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*(/[a-z0-9][a-z0-9_-]*)*$`)
	envRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
)

func ValidKey(s string) bool { return len(s) <= 200 && keyRE.MatchString(s) }
func ValidEnv(s string) bool { return len(s) <= 60 && envRE.MatchString(s) }

func Parse(data []byte) (*Definition, error) {
	var d Definition
	if err := yaml.UnmarshalWithOptions(data, &d, yaml.Strict()); err != nil {
		return nil, fmt.Errorf("parse key definition: %w", err)
	}
	if d.Format == "" {
		d.Format = "json"
	}
	if d.Source == "" {
		d.Source = SourceHuman
	}
	if d.Plan.Profile == "" {
		d.Plan.Profile = "auto"
	}
	return &d, d.Validate()
}

func FromJSON(data []byte) (*Definition, error) {
	var d Definition
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func (d *Definition) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if !ValidKey(d.Key) {
		bad("key %q: use lowercase letters, digits, - and _, separated by /", d.Key)
	}
	if !ValidEnv(d.Env) {
		bad("env %q is not valid", d.Env)
	}
	switch d.Format {
	case "json", "yaml", "text":
	default:
		bad("format %q: want json, yaml or text", d.Format)
	}
	if d.Source != SourceHuman && d.Source != SourceMachine {
		bad("source %q: want human or machine", d.Source)
	}
	switch d.Plan.Profile {
	case "auto", "low", "medium", "high", "critical":
	case "emergency":
		bad("emergency is chosen per publish, with a reason, not as a key's default")
	default:
		bad("plan.profile %q is not known", d.Plan.Profile)
	}
	if len(d.Selector) == 0 {
		bad("selector must name at least one label")
	}
	if d.Guards.Schema != "" && d.Guards.SchemaInline == "" {
		bad("guards.schema %q was not inlined: apply the key with `tg key apply`", d.Guards.Schema)
	}
	if d.Format == "text" && (d.Guards.SchemaInline != "" || d.Guards.MaxItems != nil) {
		bad("schema and max_items need a json or yaml key")
	}
	seen := map[string]bool{}
	for _, c := range d.Checks {
		if c.Name == "" || seen[c.Name] {
			bad("check names must be present and unique (%q)", c.Name)
		}
		seen[c.Name] = true
		if c.MinRequests <= 0 {
			bad("check %s: min_requests must be above 0", c.Name)
		}
		switch c.Type {
		case CheckRatio:
			if c.Bad == "" || c.Total == "" {
				bad("check %s: bad and total are required", c.Name)
			}
			if c.Alpha <= 0 || c.Alpha >= 0.5 {
				bad("check %s: alpha must be between 0 and 0.5", c.Name)
			}
			if c.MaxAbsIncrease < 0 {
				bad("check %s: max_abs_increase cannot be negative", c.Name)
			}
		case CheckQuantile:
			if c.Histogram == "" || c.Quantile <= 0 || c.Quantile >= 1 || c.MaxRatio <= 1 {
				bad("check %s: needs histogram, quantile in (0,1) and max_ratio above 1", c.Name)
			}
		default:
			bad("check %s: type %q: want ratio or quantile", c.Name, c.Type)
		}
	}
	return errors.Join(errs...)
}

// Matches reports whether an instance with these labels receives the key.
func (d *Definition) Matches(labels map[string]string) bool {
	for k, v := range d.Selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// Stratum names the group an instance belongs to. A missing label gets its own
// visible group instead of being dropped: an unlabelled server can still break.
func (d *Definition) Stratum(labels map[string]string) string {
	if len(d.Strata) == 0 {
		return "all"
	}
	names := append([]string(nil), d.Strata...)
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		v := labels[n]
		if v == "" {
			v = "(none)"
		}
		parts[i] = n + "=" + v
	}
	return strings.Join(parts, ",")
}
