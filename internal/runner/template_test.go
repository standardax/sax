package runner

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

func TestAgentTemplates(t *testing.T) {
	c := CredentialSpec{Name: "db", Flow: FlowStatic,
		AgentEnv:      map[string]string{"password": "PGPASSWORD"},
		AgentTemplate: map[string]string{"DATABASE_URL": "postgresql://app:{{.password}}@db.example.com/app?sslmode=require", "DSN": "{{ .password }}|{{.user}}"}, Placement: map[string][]string{"password": {"header:Authorization"}, "user": {"header:Authorization"}}}
	real := map[string]string{"password": "REAL-pw-0123456789", "user": "REAL-user-0123456"}
	ph := map[string]string{"password": "ph-pw-0000000000000", "user": "ph-user-000000000"}
	vars, err := agentVars(c, real, ph, false)
	if err != nil {
		t.Fatal(err)
	}
	if vars["DATABASE_URL"] != "postgresql://app:ph-pw-0000000000000@db.example.com/app?sslmode=require" || vars["DSN"] != "ph-pw-0000000000000|ph-user-000000000" || vars["PGPASSWORD"] != ph["password"] {
		t.Fatalf("vars %v", vars)
	}
	// Fresh placeholders: one per part, the same in the variable and the template.
	fresh, err := agentVars(c, real, ph, true)
	if err != nil {
		t.Fatal(err)
	}
	if fresh["PGPASSWORD"] == ph["password"] || !strings.Contains(fresh["DATABASE_URL"], ":"+fresh["PGPASSWORD"]+"@") {
		t.Fatalf("fresh %v", fresh)
	}
	// Signing: the real value, which the agent holds.
	c.Flow = FlowSigning
	if s, _ := agentVars(c, real, ph, false); !strings.Contains(s["DATABASE_URL"], real["password"]) {
		t.Fatalf("signing %v", s)
	}
	// A part with no value is an error, not an empty secret.
	c.Flow = FlowStatic
	c.AgentTemplate = map[string]string{"URL": "x://{{.token}}@h"}
	if _, err := agentVars(c, real, ph, false); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("a missing part: %v", err)
	}
	for _, bad := range []string{"no parts here", "x://{{.a}}{{env \"x\"}}", "{{.a}"} {
		if _, err := TemplateParts(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// A saved run's offline Exec reads the template's parts from the record's placeholders.
	c.AgentTemplate = map[string]string{"DATABASE_URL": "postgresql://app:{{.password}}@db.example.com/app"}
	env, err := SavedCredEnv(&rec.Record{Placeholders: map[string]string{"db/password": "ph-pw-1111111111"}}, []CredentialSpec{c}, nil)("db", false)
	if err != nil || env["DATABASE_URL"] != "postgresql://app:ph-pw-1111111111@db.example.com/app" {
		t.Fatalf("saved %v %v", env, err)
	}
	if owned := envOwned("DATABASE_URL", []CredentialSpec{c}); owned == "" {
		t.Error("World.Env may set a template's variable")
	}
}
