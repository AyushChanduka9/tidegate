package demo

import (
	"encoding/json"
	"os"
	"testing"

	"tidegate/internal/guard"
	"tidegate/internal/keydef"
)

// Every scenario has to belong to a service of the fleet, and the guards have
// to stop exactly those that say so.
func TestScenariosFitTheFleet(t *testing.T) {
	data, err := os.ReadFile("../../deploy/compose/demo.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Scenarios []struct {
			ID, Env, Key, Expect string
			Content              map[string]any
		}
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	list, err := Services()
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Service{}
	for _, s := range list {
		byKey[s.Key] = s
	}
	used := map[string]bool{}
	for _, sc := range file.Scenarios {
		sv, ok := byKey[sc.Key]
		if !ok {
			t.Errorf("%s: no service reads %s", sc.ID, sc.Key)
			continue
		}
		used[sc.Key] = true
		def, err := keydef.Parse([]byte(sv.KeyYAML))
		if err != nil {
			t.Fatalf("%s: %v", sc.Key, err)
		}
		if err := guard.Check(def, sv.Good, nil); err != nil {
			t.Errorf("%s: first version: %v", sc.Key, err)
		}
		sc.Content["revision"] = 1798175421 // the dashboard adds this, so that a scenario can run again
		content, _ := json.Marshal(sc.Content)
		err = guard.Check(def, content, sv.Good)
		if rejected := err != nil; rejected != (sc.Expect == "REJECTED") {
			t.Errorf("%s expects %s, guards said: %v", sc.ID, sc.Expect, err)
		}
	}
	if len(used) != len(byKey) {
		t.Errorf("%d of %d services have a scenario", len(used), len(byKey))
	}
}
