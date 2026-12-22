package selection

import (
	"strings"
	"testing"

	"github.com/Upstate-run/kamal-autodeploy/internal/config"
)

// recoveryWorld is two units with c1, c2 and c3 on main, all green, both deployed at c3.
func recoveryWorld(t *testing.T) (*world, string, string, string) {
	cfg := twoConfig(t)
	cfg.ToolVersion = "v1.2.4"
	w := newWorld(t, cfg)
	c1 := w.repo.commit("c1", "", map[string]string{"app/a.rb": "1", "services/edge/a": "1"})
	c2 := w.repo.commit("c2", c1, map[string]string{"app/a.rb": "2"})
	c3 := w.repo.commit("c3", c2, map[string]string{"app/a.rb": "3"})
	w.repo.push(c1, c2, c3)
	for _, c := range []string{c1, c2, c3} {
		w.gh.green(c, ciWorkflow, edgeWorkflow)
	}
	w.seedDeployed("rails", c3)
	w.seedDeployed("edge", c3)
	return w, c1, c2, c3
}

// next appends a green commit that changes rails.
func (w *world) next(label string) string {
	c := w.repo.commit(label, w.repo.head(), map[string]string{"app/a.rb": label})
	w.repo.push(c)
	w.gh.green(c, ciWorkflow, edgeWorkflow)
	return c
}

func (w *world) selectOne(action, unit, version string) Decision {
	w.t.Helper()
	ds, err := Select(Input{Config: w.cfg, Repo: testRepo, Event: "workflow_dispatch", TriggerSHA: w.repo.head(),
		BranchRef: "refs/remotes/origin/main", Action: action, Unit: unit, Version: version}, w.api, w.repo)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, d := range ds {
		if d.Unit == unit {
			d.Repo = testRepo
			return d
		}
	}
	w.t.Fatal("no decision")
	return Decision{}
}

func (w *world) guard(d Decision, runID string) (GuardResult, error) {
	unit, _ := w.cfg.Unit(d.Unit)
	return Guard(w.api, w.cfg, unit, d, runID, "")
}

var recoveries = []string{ActionRedeploy, ActionRebuild}

func TestRecoveryRunsOnlyTheRequestedUnitAndHoldsIt(t *testing.T) {
	for _, action := range recoveries {
		t.Run(action, func(t *testing.T) {
			w, c1, _, c3 := recoveryWorld(t)
			// edge has a pending change; a recovery of rails must not deploy it.
			c4 := w.repo.commit("c4", c3, map[string]string{"services/edge/a": "4"})
			w.repo.push(c4)
			w.gh.green(c4, ciWorkflow, edgeWorkflow)
			edgeBefore := w.gh.count("edge")

			got := w.run("workflow_dispatch", c4, nil, action, "rails", c1)
			expect(t, got, map[string]string{"rails": action, "edge": ActionSkip})
			if got["rails"].SHA != c1 || got["rails"].Version != c1 {
				t.Fatalf("must use the requested commit: %+v", got["rails"])
			}
			if w.gh.count("edge") != edgeBefore {
				t.Fatal("another unit was changed")
			}
			d := w.gh.latest("rails")
			if d.SHA != c1 || d.payload.Kind != action || d.payload.Unit != "rails" || d.payload.Version != c1 || d.payload.RunID != "1" || d.payload.AutomaticHead != "" {
				t.Fatalf("recorded %s %+v", d.SHA, d.payload)
			}

			c5 := w.next("c5")
			got = w.auto(c5, nil)
			if got["rails"].Action != ActionSkip || !strings.Contains(got["rails"].Reason, "held at "+action) || got["rails"].Attention != "" {
				t.Fatalf("must hold: %+v", got["rails"])
			}
			expect(t, got, map[string]string{"edge": ActionDeploy})
			// A manual deploy releases it.
			expect(t, w.run("workflow_dispatch", c5, nil, ActionDeploy, "rails"), map[string]string{"rails": ActionDeploy})
			c6 := w.next("c6")
			expect(t, w.auto(c6, nil), map[string]string{"rails": ActionDeploy})
		})
	}
}

func TestFailedRecoveryHoldsLikeAFailedRollback(t *testing.T) {
	for _, action := range recoveries {
		for _, outcome := range []string{"failure", "cancelled", "skipped"} {
			t.Run(action+" "+outcome, func(t *testing.T) {
				w, c1, _, _ := recoveryWorld(t)
				w.run("workflow_dispatch", w.repo.head(), map[string]string{"rails": outcome}, action, "rails", c1)
				c4 := w.next("c4")
				got := w.auto(c4, nil)["rails"]
				if got.Action != ActionSkip || !strings.Contains(got.Reason, "last "+action+" did not succeed") || !strings.Contains(got.Attention, "action=deploy") {
					t.Fatalf("got %+v", got)
				}
				// A failed manual deploy does not clear it; a successful recovery replaces it with a plain hold.
				w.run("workflow_dispatch", c4, map[string]string{"rails": "failure"}, ActionDeploy, "rails")
				if got := w.auto(c4, nil)["rails"]; got.Attention == "" {
					t.Fatalf("cleared by a failed deploy: %+v", got)
				}
				w.run("workflow_dispatch", c4, nil, action, "rails", c1)
				if got := w.auto(c4, nil)["rails"]; got.Attention != "" || !strings.Contains(got.Reason, "held at") {
					t.Fatalf("got %+v", got)
				}
				w.run("workflow_dispatch", c4, nil, ActionDeploy, "rails")
				c5 := w.next("c5")
				expect(t, w.auto(c5, nil), map[string]string{"rails": ActionDeploy})
			})
		}
	}
}

func TestRecoveryEligibility(t *testing.T) {
	for _, action := range recoveries {
		t.Run(action, func(t *testing.T) {
			w, c1, _, c3 := recoveryWorld(t)
			side := w.repo.commit("side", c1, map[string]string{"app/a.rb": "side"})
			w.gh.green(side, ciWorkflow, edgeWorkflow)
			red := w.next("red")
			w.gh.ci(red, ciWorkflow, "completed", "failure")
			pending := w.next("pending")
			w.gh.ci(pending, ciWorkflow, "in_progress", "")
			noCI := w.repo.commit("noci", pending, map[string]string{"app/a.rb": "noci"})
			w.repo.push(noCI)
			cases := map[string]string{
				"":                  "full 40-character",
				"v1":                "full 40-character",
				"main":              "full 40-character",
				c1[:12]:             "full 40-character",
				strings.ToUpper(c3): "full 40-character",
				shaOf("unknown"):    "not on main",
				side:                "not on main",
				red:                 "is failed",
				pending:             "is pending",
				noCI:                "is absent",
			}
			before := w.gh.count("rails")
			for version, want := range cases {
				got := w.run("workflow_dispatch", w.repo.head(), nil, action, "rails", version)["rails"]
				if got.Action != ActionSkip || !strings.Contains(got.Reason, want) || got.Attention == "" {
					t.Errorf("%q: %+v", version, got)
				}
			}
			if w.gh.count("rails") != before {
				t.Error("a refused request must not record anything")
			}
			// Every workflow the unit requires counts, not only the first.
			partial := w.next("partial")
			w.gh.ci(partial, edgeWorkflow, "completed", "failure")
			if got := w.selectOne(action, "edge", partial); got.Action != ActionSkip || !strings.Contains(got.Reason, "Phoenix edge") {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestRecoveryGuardRechecksRightBeforeTheChange(t *testing.T) {
	for _, action := range recoveries {
		t.Run(action, func(t *testing.T) {
			refused := func(name string, change func(w *world, d *Decision), want string) {
				t.Run(name, func(t *testing.T) {
					w, c1, _, _ := recoveryWorld(t)
					d := w.selectOne(action, "rails", c1)
					change(w, &d)
					before := w.gh.count("rails")
					g, err := w.guard(d, "5")
					if err == nil || g.Proceed || !strings.Contains(err.Error(), want) {
						t.Fatalf("got %+v, %v", g, err)
					}
					if w.gh.count("rails") != before {
						t.Fatal("recorded a refused request")
					}
				})
			}
			refused("CI rerun failed", func(w *world, d *Decision) { w.gh.ci(d.SHA, ciWorkflow, "completed", "failure") }, "is failed")
			refused("history rewritten", func(w *world, d *Decision) {
				other := w.repo.commit("other", "", map[string]string{"x": "1"})
				w.repo.branch = []string{other}
			}, "is not on main")
			refused("API failure", func(w *world, d *Decision) {
				w.gh.failPaths = map[string]int{"/repos/" + testRepo + "/actions/runs": 500}
			}, "answered 500")
			refused("newer run changed the unit", func(w *world, d *Decision) {
				w.runID = "9"
				w.run("workflow_dispatch", w.repo.head(), nil, ActionDeploy, "rails")
			}, "newer run")
			refused("automatic", func(w *world, d *Decision) { d.AutomaticHead = d.SHA }, "manual request")
			refused("version differs", func(w *world, d *Decision) { d.Version = shaOf("x") }, "manual request")

			w, c1, _, _ := recoveryWorld(t)
			d := w.selectOne(action, "rails", c1)
			if _, err := Guard(w.api, w.cfg, config.Unit{ID: "rails", Environment: "production-rails"}, d, "5", ""); err == nil {
				t.Fatal("no required CI must be refused")
			}
			if g, err := w.guard(d, "5"); err != nil || !g.Proceed || g.DeploymentID == 0 {
				t.Fatalf("got %+v, %v", g, err)
			}
		})
	}
}

// Re-running an older run's job reuses its selection, which predates the recovery.
func TestRerunOfAnOlderDeployDoesNotUndoARecovery(t *testing.T) {
	for _, activation := range []string{config.ActivationAutomatic, config.ActivationManual} {
		for _, kind := range []string{ActionRollback, ActionRedeploy, ActionRebuild} {
			t.Run(activation+" "+kind, func(t *testing.T) {
				w, c1, _, c3 := recoveryWorld(t)
				old := Decision{Unit: "rails", Action: ActionDeploy, SHA: c3, Baseline: c3}
				w.cfg.Activation = activation
				w.runID = "20"
				w.run("workflow_dispatch", c3, nil, kind, "rails", c1)
				before := w.gh.count("rails")
				g, err := w.guard(old, "10")
				if err != nil || g.Proceed || !g.Held {
					t.Fatalf("got %+v, %v", g, err)
				}
				if w.gh.count("rails") != before {
					t.Fatal("recorded a held deploy")
				}
				// A deploy requested afterwards goes ahead.
				if g, err := w.guard(w.selectOne(ActionDeploy, "rails", ""), "30"); err != nil || !g.Proceed {
					t.Fatalf("got %+v, %v", g, err)
				}
			})
		}
	}
}

func TestRecoveryNeedsTheNewTool(t *testing.T) {
	for _, action := range recoveries {
		w, c1, _, _ := recoveryWorld(t)
		w.cfg.ToolVersion = "v1.2.3"
		if _, err := Select(Input{Config: w.cfg, Repo: testRepo, Event: "workflow_dispatch", TriggerSHA: w.repo.head(),
			BranchRef: "refs/remotes/origin/main", Action: action, Unit: "rails", Version: c1}, w.api, w.repo); err == nil {
			t.Fatal("older pin accepted " + action)
		}
	}
}

// A re-run keeps its run ID, so after rollback 20 and manual deploy 30, re-running the
// rollback leaves a hold with a lower ID than the deploy being re-run.
func TestRerunNeverCrossesAHold(t *testing.T) {
	w, c1, _, c3 := recoveryWorld(t)
	rollback := func() {
		w.runID = "20"
		w.run("workflow_dispatch", c3, nil, ActionRollback, "rails", c1)
	}
	rollback()
	deploy := w.selectOne(ActionDeploy, "rails", "")
	if g, err := w.guard(deploy, "30"); err != nil || !g.Proceed {
		t.Fatalf("got %+v, %v", g, err)
	} else if err := Record(w.api, g.DeploymentID, "success", ""); err != nil {
		t.Fatal(err)
	}
	// Not held: a re-run of the deploy behaves as before.
	deploy.Rerun = true
	if g, err := w.guard(deploy, "30"); err != nil || !g.Proceed {
		t.Fatalf("got %+v, %v", g, err)
	} else if err := Record(w.api, g.DeploymentID, "success", ""); err != nil {
		t.Fatal(err)
	}
	rollback()
	before := w.gh.count("rails")
	g, err := w.guard(deploy, "30")
	if err != nil || g.Proceed || !g.Held || !strings.Contains(g.Reason, "dispatch action=deploy again") {
		t.Fatalf("got %+v, %v", g, err)
	}
	if w.gh.count("rails") != before {
		t.Fatal("recorded a held deploy")
	}
}

func TestRerunOfARecoveryIsRefused(t *testing.T) {
	for _, action := range recoveries {
		t.Run(action, func(t *testing.T) {
			w, c1, _, _ := recoveryWorld(t)
			d := w.selectOne(action, "rails", c1)
			if g, err := w.guard(d, "30"); err != nil || !g.Proceed {
				t.Fatalf("got %+v, %v", g, err)
			} else if err := Record(w.api, g.DeploymentID, "success", ""); err != nil {
				t.Fatal(err)
			}
			d.Rerun = true
			before := w.gh.count("rails")
			g, err := w.guard(d, "30")
			if err == nil || g.Proceed || !strings.Contains(err.Error(), "dispatch again") {
				t.Fatalf("got %+v, %v", g, err)
			}
			if w.gh.count("rails") != before {
				t.Fatal("recorded a refused request")
			}
		})
	}
}
