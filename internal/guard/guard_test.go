package guard

import (
	"strings"
	"testing"

	"tidegate/internal/keydef"
)

func TestCheck(t *testing.T) {
	def := &keydef.Definition{Format: "json", Guards: keydef.Guards{
		MaxBytes: 100, MaxGrowthRatio: 1.5,
		SchemaInline: `{"type":"object","required":["features"],"properties":{"features":{"type":"array","items":{"type":"string","minLength":1}}}}`,
		MaxItems:     &keydef.MaxItems{Path: "$.features", Limit: 3},
	}}
	stable := []byte(`{"features":["a","b"]}`)
	for _, c := range []struct{ name, content, want string }{
		{"ok", `{"features":["a","c"]}`, ""},
		{"too many", `{"features":["a","b","c","d"]}`, "max_items"},
		{"blank field", `{"features":[""]}`, "schema"},
		{"missing", `{}`, "schema"},
		{"not json", `{"features":`, "format"},
		{"trailing data", `{"features":[]} {}`, "format"},
		{"growth", `{"features":["aaaaaaaaaaaaaaaaaaaaaaaaaaaa"]}`, "growth"},
		{"size", `{"features":["` + strings.Repeat("a", 100) + `"]}`, "size"},
	} {
		err := Check(def, []byte(c.content), stable)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if err := ValidateSchema(`{"$ref":"file:///etc/passwd"}`); err == nil {
		t.Error("external $ref must be refused")
	}
}

func TestChangeSize(t *testing.T) {
	if n := ChangeSize([]byte(`{"a":1,"b":2}`), []byte(`{"a":1,"b":3}`)); n != 2 {
		t.Fatalf("one changed line is one removed and one added, got %d", n)
	}
	if n := ChangeSize([]byte(`{"a":1}`), []byte(`{ "a": 1 }`)); n != 0 {
		t.Fatalf("whitespace is not a change, got %d", n)
	}
}
