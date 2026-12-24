package telemetry

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// The template wizard reads the compose file in the browser before the save reads
// it here, so the two are held to one list of cases: client/public/compose.js is
// asserted against this same file by compose_test.mjs. A case added for one is a
// case the other has to answer the same way.
func TestComposeCasesAreSharedWithTheBrowser(t *testing.T) {
	raw, err := os.ReadFile("model/testdata/compose.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name        string   `json:"name"`
		Compose     string   `json:"compose"`
		Images      []string `json:"images"`
		Service     string   `json:"service"`
		Vars        []string `json:"vars"`
		Undelivered []string `json:"undelivered"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			image, err := model.ImageInCompose(c.Compose)
			if len(c.Images) == 1 {
				if err != nil || image != c.Images[0] {
					t.Errorf("image = %q, %v; want %q", image, err, c.Images[0])
				}
			} else if err == nil {
				t.Errorf("%d tagged images were accepted as %q", len(c.Images), image)
			}
			if got := model.ServiceForTag(c.Compose); got != c.Service {
				t.Errorf("service = %q, want %q", got, c.Service)
			}
			vars := make([]model.TemplateVar, 0, len(c.Vars))
			for _, key := range c.Vars {
				vars = append(vars, model.TemplateVar{Key: key, Source: model.VarStatic})
			}
			if got := model.UndeliveredVars(c.Compose, vars); !slices.Equal(got, c.Undelivered) {
				t.Errorf("undelivered = %q, want %q", got, c.Undelivered)
			}
		})
	}
}
