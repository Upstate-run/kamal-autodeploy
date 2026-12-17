package generate

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Upstate-run/kamal-autodeploy/internal/config"
	"gopkg.in/yaml.v3"
)

func receiptInstallStep(t *testing.T) map[string]any {
	t.Helper()
	cfg, err := config.Load("../../examples/simple/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Upstate = &config.Upstate{CLIVersion: "0.2.13", SHA256: strings.Repeat("a", 64)}
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var found map[string]any
	for _, j := range tree["jobs"].(map[string]any) {
		for _, s := range j.(map[string]any)["steps"].([]any) {
			step := s.(map[string]any)
			name, _ := step["name"].(string)
			if strings.HasPrefix(name, "Install upstate CLI ") {
				found = step
				if step["continue-on-error"] != true {
					t.Fatal("optional reporting blocks job")
				}
			} else if step["continue-on-error"] == true {
				t.Fatalf("mandatory step %s became optional", name)
			}
		}
	}
	if found == nil {
		t.Fatal("missing reporting install step")
	}
	return found
}

func TestOptionalReceiptInstallationVerifiesBeforePublishingPath(t *testing.T) {
	step := receiptInstallStep(t)
	for _, kind := range []string{"download", "checksum", "archive", "nonexecutable", "symlink", "success"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			runner := filepath.Join(dir, "runner")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(runner, 0700); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(dir, "fixture.tar.gz")
			f, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "archive" {
				_, err = f.WriteString("invalid gzip")
				if err != nil {
					t.Fatal(err)
				}
			} else {
				gz := gzip.NewWriter(f)
				tw := tar.NewWriter(gz)
				data := []byte("#!/bin/sh\nexit 0\n")
				mode := int64(0755)
				if kind == "nonexecutable" {
					mode = 0644
				}
				h := &tar.Header{Name: "upstate", Mode: mode, Size: int64(len(data))}
				if kind == "symlink" {
					h.Typeflag = tar.TypeSymlink
					h.Linkname = "/bin/sh"
					h.Size = 0
				}
				if err := tw.WriteHeader(h); err != nil {
					t.Fatal(err)
				}
				if kind != "symlink" {
					if _, err := tw.Write(data); err != nil {
						t.Fatal(err)
					}
				}
				if err := tw.Close(); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(archive)
			if err != nil {
				t.Fatal(err)
			}
			checksum := fmt.Sprintf("%x", sha256.Sum256(raw))
			if kind == "checksum" {
				checksum = strings.Repeat("0", 64)
			}
			curl := `#!/bin/sh
[ "$FAIL_DOWNLOAD" != 1 ] || exit 22
while [ "$#" -gt 0 ]; do
 if [ "$1" = -o ]; then shift; output=$1; fi
 shift
done
cp "$ARCHIVE_FIXTURE" "$output"
`
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0700); err != nil {
				t.Fatal(err)
			}
			githubPath := filepath.Join(dir, "github-path")
			if err := os.WriteFile(githubPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			fail := "0"
			if kind == "download" {
				fail = "1"
			}
			cmd := exec.Command("bash", "-c", step["run"].(string))
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RUNNER_TEMP="+runner, "GITHUB_PATH="+githubPath, "UPSTATE_CLI_VERSION=0.2.13", "UPSTATE_CLI_SHA256="+checksum, "ARCHIVE_FIXTURE="+archive, "FAIL_DOWNLOAD="+fail)
			out, err := cmd.CombinedOutput()
			pathData, readErr := os.ReadFile(githubPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if kind == "success" {
				if err != nil {
					t.Fatalf("valid verified install failed: %v %s", err, out)
				}
				path := strings.TrimSpace(string(pathData))
				if path == "" {
					t.Fatal("verified binary not published")
				}
				info, err := os.Lstat(filepath.Join(path, "upstate"))
				if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
					t.Fatal("published unusable binary")
				}
			} else {
				if err == nil {
					t.Fatal("bad install incorrectly succeeded")
				}
				if len(pathData) != 0 {
					t.Fatal("failed install modified PATH")
				}
				if !strings.Contains(string(out), "::warning::Upstate CLI installation failed") {
					t.Fatalf("missing observable failure: %s", out)
				}
				entries, err := os.ReadDir(runner)
				if err != nil || len(entries) != 0 {
					t.Fatal("failed installation left files behind")
				}
			}
		})
	}
}

func TestTailscaleIsScopedAndMandatory(t *testing.T) {
	cfg, err := config.Load("../../examples/two-config/reviewed/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ToolVersion = "v0.1.8"
	cfg.Units[0].SSH.Hosts = []string{"100.101.102.103"}
	cfg.Units[0].Tailscale = &config.Tailscale{Tags: []string{"tag:deploy"}}
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	for name, value := range tree["jobs"].(map[string]any) {
		job := value.(map[string]any)
		perms := job["permissions"].(map[string]any)
		enabled := name == "deploy-"+cfg.Units[0].ID
		if (perms["id-token"] == "write") != enabled {
			t.Fatalf("OIDC permission leaked or missing in %s", name)
		}
		connect, ssh := -1, -1
		for i, value := range job["steps"].([]any) {
			step := value.(map[string]any)
			if step["name"] == "Connect to Tailscale (ephemeral OIDC identity)" {
				connect = i
				if step["continue-on-error"] != nil {
					t.Fatal("network must fail closed")
				}
				if step["if"] != "${{ steps.guard.outputs.proceed == 'true' }}" {
					t.Fatal("doctor must connect too, only after guard")
				}
				with := step["with"].(map[string]any)
				if with["ping"] != strings.Join(cfg.Units[0].SSH.Hosts, ",") || with["authkey"] != "file:${{ steps.tailscale-key.outputs.authkey_path }}" {
					t.Fatal("wrong network targets")
				}
				if step["uses"] != strings.Fields(TailscaleAction)[0] {
					t.Fatal("action must be pinned")
				}
			}
			if step["name"] == "Verify selected checkout host pins" {
				if strings.Contains(step["run"].(string), " --require-tailscale --") != enabled {
					t.Fatal("selected-checkout transport requirement leaked or missing")
				}
			}
			if step["name"] == "SSH with the dedicated CI key and pinned host keys" {
				ssh = i
			}
		}
		if enabled && (connect < 0 || ssh <= connect) {
			t.Fatal("join must precede SSH")
		}
		if !enabled && connect >= 0 {
			t.Fatal("network opt-in leaked")
		}
	}
	if !strings.Contains(string(raw), "StrictHostKeyChecking yes") {
		t.Fatal("lost host verification")
	}
	if bin, err := exec.LookPath("actionlint"); err == nil {
		path := filepath.Join(t.TempDir(), "workflow.yml")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(bin, "-shellcheck=", path).CombinedOutput(); err != nil {
			t.Fatalf("actionlint: %s: %v", out, err)
		}
	}
}

func TestPreviewCannotReachDeployJobsOrSecrets(t *testing.T) {
	cfg, err := config.Load("../../examples/two-config/reviewed/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ToolVersion = "v0.1.9"
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	events := tree["on"].(map[string]any)["pull_request"].(map[string]any)["types"].([]any)
	foundEdited := false
	for _, event := range events {
		foundEdited = foundEdited || event == "edited"
	}
	if !foundEdited {
		t.Fatal("PR title/body edits must refresh the preview")
	}
	jobs := tree["jobs"].(map[string]any)
	preview := jobs["preview"].(map[string]any)
	perms := preview["permissions"].(map[string]any)
	if len(perms) != 1 || perms["contents"] != "read" || preview["environment"] != nil {
		t.Fatal("preview has privileged access")
	}
	previewYAML, _ := yaml.Marshal(preview)
	for _, forbidden := range []string{"secrets.", "GITHUB_TOKEN", "pull_request_target", "bundle exec", "tailscale-key", "guard --", "deploy --"} {
		if strings.Contains(string(previewYAML), forbidden) {
			t.Fatalf("preview includes %s", forbidden)
		}
	}
	if jobs["select"].(map[string]any)["if"] != "${{ github.event_name != 'pull_request' }}" {
		t.Fatal("PR can enter deploy selection")
	}
	edge := jobs["deploy-"+cfg.Units[1].ID].(map[string]any)
	if !strings.Contains(edge["if"].(string), "outputs.held != 'true'") {
		t.Fatal("dependency can bypass a newly established hold")
	}
}

func TestOlderToolPinKeepsCompatibleWorkflow(t *testing.T) {
	cfg, err := config.Load("../../examples/two-config/reviewed/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ToolVersion = "v0.1.9-0.20261110120000-abcdefabcdef"
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, unsupported := range []string{"pull_request:", "preview --base", "outputs.held"} {
		if strings.Contains(string(raw), unsupported) {
			t.Fatalf("old pin emits %s", unsupported)
		}
	}
	cfg.ToolVersion = "v0.1.9"
	raw, err = Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "preview --base") {
		t.Fatal("new pin lacks preview")
	}
}

// kamalStep returns the "Run Kamal" step of the generated workflow.
func kamalStep(t *testing.T, cfg *config.Config) map[string]any {
	t.Helper()
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	for _, j := range tree["jobs"].(map[string]any) {
		steps, _ := j.(map[string]any)["steps"].([]any)
		for _, s := range steps {
			step := s.(map[string]any)
			if name, _ := step["name"].(string); strings.HasPrefix(name, "Run Kamal (") {
				return step
			}
		}
	}
	t.Fatal("missing Run Kamal step")
	return nil
}

func TestUpstateConfigSnapshotIsBoundToTheOperationAndFailsOpen(t *testing.T) {
	cfg, err := config.Load("../../examples/simple/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Upstate = &config.Upstate{CLIVersion: "0.2.13", SHA256: strings.Repeat("a", 64)}
	cfg.ToolVersion = "v1.1.0"
	step := kamalStep(t, cfg)
	env := step["env"].(map[string]any)
	op, _ := env[UpstateOperationEnv].(string)
	for _, part := range []string{"github.run_id", "github.run_attempt", cfg.Units[0].ID} {
		if !strings.Contains(op, part) {
			t.Fatalf("operation ID %q must include %s so attempts never share evidence", op, part)
		}
	}
	run, _ := step["run"].(string)
	snapshot := strings.Index(run, "upstate hook snapshot")
	kamal := strings.Index(run, `case "$ACTION"`)
	if snapshot < 0 || kamal < 0 || snapshot > kamal {
		t.Fatalf("snapshot must run before Kamal:\n%s", run)
	}
	if !strings.Contains(run, "command -v upstate") || !strings.Contains(run, "|| echo") {
		t.Fatalf("snapshot must be optional and fail open:\n%s", run)
	}
	for _, forbidden := range []string{"curl", "ssh ", "KAMAL_AUTODEPLOY_SSH_KEY", "secrets."} {
		if strings.Contains(run[snapshot:kamal], forbidden) {
			t.Fatalf("snapshot step touches %s", forbidden)
		}
	}
}

func TestWorkflowWithoutUpstateIsUnchangedByConfigSnapshots(t *testing.T) {
	cfg, err := config.Load("../../examples/simple/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Upstate = nil
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "UPSTATE") || strings.Contains(string(raw), "hook snapshot") {
		t.Fatal("standalone workflow must not mention Upstate")
	}
}

func TestOperationIDIsProvidedOnlyWithUpstate(t *testing.T) {
	cfg, err := config.Load("../../examples/simple/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		for _, name := range KamalProvidedVariables(cfg, cfg.Units[0]) {
			if name == UpstateOperationEnv {
				return true
			}
		}
		return false
	}
	cfg.Upstate = nil
	if has() {
		t.Fatal("standalone workflow must not provide an Upstate operation ID")
	}
	cfg.Upstate = &config.Upstate{CLIVersion: "0.2.13", SHA256: strings.Repeat("a", 64)}
	cfg.ToolVersion = "v1.1.0"
	if !has() {
		t.Fatal("readiness checks must recognize the supplied operation ID")
	}
}

func TestSnapshotUsesEachUnitsOwnConfigAndDestination(t *testing.T) {
	cfg, err := config.Load("../../examples/two-config/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Upstate = &config.Upstate{CLIVersion: "0.2.13", SHA256: strings.Repeat("a", 64)}
	cfg.ToolVersion = "v1.1.0"
	cfg.Units[0].Destination = "production"
	cfg.Units[1].Destination = ""
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	jobs := tree["jobs"].(map[string]any)
	for i, u := range cfg.Units {
		var run, op string
		steps, _ := jobs["deploy-"+u.ID].(map[string]any)["steps"].([]any)
		for _, s := range steps {
			step := s.(map[string]any)
			if name, _ := step["name"].(string); strings.HasPrefix(name, "Run Kamal (") {
				run, _ = step["run"].(string)
				op, _ = step["env"].(map[string]any)[UpstateOperationEnv].(string)
			}
		}
		want := "upstate hook snapshot -c " + shellQuote(u.Config)
		if i == 0 {
			want += " -d " + shellQuote("production")
		}
		if !strings.Contains(run, want+" ||") {
			t.Fatalf("unit %s: snapshot must pass its own selectors, want %q in:\n%s", u.ID, want, run)
		}
		if i == 1 && strings.Contains(run, "hook snapshot -c "+shellQuote(u.Config)+" -d") {
			t.Fatalf("unit %s has no destination; none may be invented", u.ID)
		}
		if !strings.HasSuffix(op, "-"+u.ID) {
			t.Fatalf("operation ID %q must be unique per unit %s", op, u.ID)
		}
	}
}

func whoShippedWorkflow(t *testing.T, cliVersion string, toolVersion ...string) (map[string]any, []map[string]any) {
	t.Helper()
	cfg, err := config.Load("../../examples/simple/.kamal-autodeploy.yml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Upstate = &config.Upstate{CLIVersion: cliVersion, SHA256: strings.Repeat("a", 64)}
	cfg.ToolVersion = strings.Repeat("a", 40) // a source build, which has every feature
	if len(toolVersion) > 0 {
		cfg.ToolVersion = toolVersion[0]
	}
	raw, err := Workflow(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var found []map[string]any
	for name, j := range tree["jobs"].(map[string]any) {
		if name == "select" || name == "report" {
			continue
		}
		for _, s := range j.(map[string]any)["steps"].([]any) {
			step := s.(map[string]any)
			if n, _ := step["name"].(string); strings.HasPrefix(n, "Look up who shipped") {
				found = append(found, step)
			}
		}
	}
	return tree, found
}

func TestWhoShippedStepNeedsActorCapableCLI(t *testing.T) {
	_, old := whoShippedWorkflow(t, "0.2.73")
	if len(old) != 0 {
		t.Fatal("an older CLI pin must not gain the who-shipped step")
	}
	if _, oldTool := whoShippedWorkflow(t, "0.2.74", "v1.2.1"); len(oldTool) != 0 {
		t.Fatal("an older tool pin must not gain the who-shipped step, even with CLI 0.2.74")
	}
	tree, steps := whoShippedWorkflow(t, "0.2.74")
	if len(steps) == 0 {
		t.Fatal("0.2.74 pin has no who-shipped step")
	}
	for _, j := range tree["jobs"].(map[string]any) {
		job := j.(map[string]any)
		perms, _ := job["permissions"].(map[string]any)
		hasStep := false
		for _, s := range job["steps"].([]any) {
			if n, _ := s.(map[string]any)["name"].(string); strings.HasPrefix(n, "Look up who shipped") {
				hasStep = true
			}
		}
		if hasStep && perms["pull-requests"] != "read" {
			t.Fatalf("deploy job needs pull-requests: read, has %v", perms)
		}
		if !hasStep && perms["pull-requests"] != nil {
			t.Fatalf("job without the lookup must not hold pull-requests: %v", perms)
		}
	}
	step := steps[0]
	if step["timeout-minutes"] != 2 {
		t.Fatal("lookup needs a short timeout")
	}
	if step["continue-on-error"] != true {
		t.Fatal("lookup must not fail the deploy")
	}
}

func TestWhoShippedScript(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	_, steps := whoShippedWorkflow(t, "0.2.74")
	script := steps[0]["run"].(string)
	sha := strings.Repeat("a", 40)
	pr := func(number int, login, base, mergeSHA string, merged bool) string {
		mergedAt := "null"
		if merged {
			mergedAt = `"2026-12-17T00:00:00Z"`
		}
		return fmt.Sprintf(`{"number":%d,"user":{"login":%q},"base":{"ref":%q},"merge_commit_sha":%q,"merged_at":%s}`, number, login, base, mergeSHA, mergedAt)
	}
	list := func(prs ...string) string { return "[" + strings.Join(prs, ",") + "]" }
	for _, tc := range []struct {
		name, pulls, merged, want string
	}{
		{"merged", list(pr(7, "alice", "main", sha, true)), "bob", "UPSTATE_PR_AUTHOR=alice\nUPSTATE_PR_MERGER=bob\n"},
		{"bot author", list(pr(8, "dependabot[bot]", "main", sha, true)), "bob", "UPSTATE_PR_AUTHOR=dependabot[bot]\nUPSTATE_PR_MERGER=bob\n"},
		{"managed user", list(pr(7, "mona-cat_octo", "main", sha, true)), "", "UPSTATE_PR_AUTHOR=mona-cat_octo\n"},
		{"direct push", "[]", "", ""},
		{"no merger", list(pr(7, "alice", "main", sha, true)), "", "UPSTATE_PR_AUTHOR=alice\n"},
		{"unsafe login", list(pr(7, "a@b.com", "main", sha, true)), "x y", ""},
		{"open PR", list(pr(7, "alice", "main", sha, false)), "bob", ""},
		{"merged into another base", list(pr(7, "alice", "release", sha, true)), "bob", ""},
		{"merge commit is another commit", list(pr(7, "alice", "main", strings.Repeat("b", 40), true)), "bob", ""},
		{"multiple PRs", list(pr(5, "open-user", "main", sha, false), pr(6, "other-base", "release", sha, true), pr(7, "alice", "main", sha, true)), "bob", "UPSTATE_PR_AUTHOR=alice\nUPSTATE_PR_MERGER=bob\n"},
		{"api failure", "FAIL", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gh := `#!/bin/sh
case "$2" in
 */commits/*/pulls) [ "$FAKE_PULLS" != FAIL ] || exit 1; printf '%s' "$FAKE_PULLS" | jq -r "$4" ;;
 */pulls/*) printf '%s\n' "$FAKE_MERGED" ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(gh), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "timeout"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			envFile := filepath.Join(dir, "env")
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "REPOSITORY=o/r", "DEPLOY_SHA="+sha, "DEPLOY_BRANCH=main", "GITHUB_ENV="+envFile, "GITHUB_SERVER_URL=https://ghe.example.com", "FAKE_PULLS="+tc.pulls, "FAKE_MERGED="+tc.merged)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("lookup failed the step: %v %s", err, out)
			}
			got, _ := os.ReadFile(envFile)
			if string(got) != tc.want {
				t.Fatalf("GITHUB_ENV = %q, want %q", got, tc.want)
			}
		})
	}
}
