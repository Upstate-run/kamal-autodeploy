package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guard command the generated deploy job runs for a redeploy or rebuild.
func TestGuardCommandRechecksARecovery(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, c := range []struct{ name, conclusion, path, want string }{
		{"eligible", "success", ".github/workflows/ci.yml", ""},
		{"CI failed", "failure", ".github/workflows/ci.yml", "is failed"},
		{"another workflow passed", "success", ".github/workflows/other.yml", "is absent"},
	} {
		for _, action := range []string{"redeploy", "rebuild"} {
			t.Run(action+" "+c.name, func(t *testing.T) {
				var payloads []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/deployments"):
						body, _ := io.ReadAll(r.Body)
						payloads = append(payloads, string(body))
						io.WriteString(w, `{"id":7}`)
					case r.Method == "POST":
						io.WriteString(w, `{}`)
					case strings.HasSuffix(r.URL.Path, "/deployments"):
						io.WriteString(w, `[]`)
					case strings.HasSuffix(r.URL.Path, "/commits/main"):
						io.WriteString(w, `{"sha":"`+strings.Repeat("b", 40)+`"}`)
					case strings.Contains(r.URL.Path, "/compare/"):
						io.WriteString(w, `{"status":"ahead"}`)
					case strings.HasSuffix(r.URL.Path, "/actions/runs"):
						io.WriteString(w, `{"workflow_runs":[{"id":1,"path":"`+c.path+`","head_sha":"`+sha+`","head_branch":"main","event":"push","status":"completed","conclusion":"`+c.conclusion+`","repository":{"full_name":"acme/shop"},"head_repository":{"full_name":"acme/shop"}}]}`)
					default:
						w.WriteHeader(404)
					}
				}))
				defer server.Close()
				dir := t.TempDir()
				env := map[string]string{"GITHUB_API_URL": server.URL, "GITHUB_TOKEN": "t", "GITHUB_REPOSITORY": "acme/shop",
					"GITHUB_RUN_ID": "42", "GITHUB_RUN_ATTEMPT": "1", "GITHUB_OUTPUT": filepath.Join(dir, "out"), "GITHUB_STEP_SUMMARY": filepath.Join(dir, "summary")}
				e, out := testEnv(dir)
				e.Getenv = func(k string) string { return env[k] }
				err := Run(e, []string{"guard", "--unit", "web", "--environment", "production", "--branch", "main",
					"--action", action, "--sha", sha, "--version", sha, "--require", ".github/workflows/ci.yml"})
				summary, _ := os.ReadFile(env["GITHUB_STEP_SUMMARY"])
				if c.want != "" {
					if err == nil || !strings.Contains(err.Error(), c.want) || len(payloads) != 0 || len(summary) != 0 {
						t.Fatalf("err %v, payloads %v\n%s", err, payloads, out)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				payload := `"payload":{"unit":"web","kind":"` + action + `","version":"` + sha + `","run_id":"42"}`
				if len(payloads) != 1 || !strings.Contains(payloads[0], payload) {
					t.Fatalf("payloads %v", payloads)
				}
				if want := "Nothing reverses database migrations, and the normal Kamal deploy hooks run."; !strings.Contains(string(summary), want) {
					t.Fatalf("summary %q", summary)
				}
			})
		}
	}
}

func TestIsRerun(t *testing.T) {
	for _, c := range []struct {
		actions, runID, attempt string
		want                    bool
	}{
		{"", "", "", false},
		{"", "", "2", false},
		{"true", "42", "1", false},
		{"true", "42", "2", true},
		{"true", "42", "", true},
		{"true", "42", "x", true},
		{"true", "42", "0", true},
		{"", "42", "", true},
		{"true", "", "", true},
	} {
		env := map[string]string{"GITHUB_ACTIONS": c.actions, "GITHUB_RUN_ID": c.runID, "GITHUB_RUN_ATTEMPT": c.attempt}
		if got := isRerun(&Env{Getenv: func(k string) string { return env[k] }}); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// Kamal colours this line and exits 0; the rollback check fails the step.
func TestKnownErrorLineNamesAMissingContainer(t *testing.T) {
	line := "The app version 'abc123' is not available as a container (use 'kamal app containers' for available versions)"
	got, ok := knownErrorLine("[web] " + line)
	if !ok || got != line {
		t.Fatalf("got %q, %v", got, ok)
	}
}
